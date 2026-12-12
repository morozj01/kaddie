package session_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
	"github.com/kaddieorg/kaddie/pkg/session"
)

var t0 = time.Date(2026, 11, 1, 9, 0, 0, 123456789, time.UTC)

func draft(t *testing.T, run, actor, typ string, data any) session.Draft {
	t.Helper()
	d, err := session.NewDraft(run, actor, typ, data)
	if err != nil {
		t.Fatalf("NewDraft(%s): %v", typ, err)
	}
	return d
}

func mustSeal(t *testing.T, sid string, tail session.Tail, now time.Time, drafts ...session.Draft) ([]session.Record, [][]byte, session.Tail) {
	t.Helper()
	recs, lines, next, err := session.Seal(sid, tail, now, drafts)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	return recs, lines, next
}

func sampleChain(t *testing.T) [][]byte {
	t.Helper()
	_, lines, tail := mustSeal(t, "ses_1", session.Tail{}, t0,
		draft(t, "", "human:ann", "session_started", session.SessionStarted{Source: session.SourceHuman, RequestedBy: "ann", Title: "t"}),
		draft(t, "", "human:ann", "message", session.Message{Text: "hello"}),
	)
	_, more, _ := mustSeal(t, "ses_1", tail, t0.Add(time.Second),
		draft(t, "run_1", "kaddie-sessions", "run_queued", session.RunQueued{Attempt: 1, QueuedBy: session.QueuedByHuman, Reason: "Start", InputThroughSeq: 2}),
		draft(t, "run_1", "kaddie-agent", "llm_turn", map[string]any{"model": "m", "n": 1}),
	)
	return append(lines, more...)
}

func verifyAll(sid string, lines [][]byte) error {
	v := session.NewVerifier(sid, 0, "")
	for _, l := range lines {
		if _, err := v.Next(l); err != nil {
			return err
		}
	}
	return nil
}

func breakKind(t *testing.T, err error) session.BreakKind {
	t.Helper()
	if !errors.Is(err, session.ErrIntegrity) {
		t.Fatalf("error %v does not wrap ErrIntegrity", err)
	}
	var ie *session.IntegrityError
	if !errors.As(err, &ie) {
		t.Fatalf("error %v is not an IntegrityError", err)
	}
	return ie.Kind
}

func TestSealCanonicalLineAndHash(t *testing.T) {
	recs, lines, tail := mustSeal(t, "ses_1", session.Tail{}, t0,
		draft(t, "", "human:ann", "message", map[string]any{"text": "héllo", "b": 2, "a": 1}),
	)
	line := lines[0]

	canon, err := canonicaljson.Transform(line)
	if err != nil || !bytes.Equal(canon, line) {
		t.Fatalf("line is not canonical:\n%s\n%s (%v)", line, canon, err)
	}

	var withoutHash map[string]json.RawMessage
	if err := json.Unmarshal(line, &withoutHash); err != nil {
		t.Fatal(err)
	}
	delete(withoutHash, "hash")
	b, err := canonicaljson.Marshal(withoutHash)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if want := "sha256:" + hex.EncodeToString(sum[:]); recs[0].Hash != want || tail.Hash != want {
		t.Fatalf("hash = %s, tail = %s, want %s", recs[0].Hash, tail.Hash, want)
	}
	if recs[0].Prev != "" || recs[0].Seq != 1 || recs[0].V != session.SchemaVersion {
		t.Fatalf("unexpected first record %+v", recs[0])
	}
}

func TestSealTimestamps(t *testing.T) {
	recs, _, tail := mustSeal(t, "s", session.Tail{}, t0,
		draft(t, "", "a", "note", map[string]any{}),
		draft(t, "", "a", "note", map[string]any{}),
	)
	if recs[0].TS != "2026-11-01T09:00:00.123Z" || recs[1].TS != recs[0].TS {
		t.Fatalf("ts = %q, %q; want ms precision and a shared value", recs[0].TS, recs[1].TS)
	}

	earlier := t0.Add(-time.Hour)
	recs, _, next := mustSeal(t, "s", tail, earlier, draft(t, "", "a", "note", map[string]any{}))
	if recs[0].TS != "2026-11-01T09:00:00.123Z" {
		t.Fatalf("clock going backwards produced ts %q", recs[0].TS)
	}
	if recs[0].Seq != 3 || recs[0].Prev != tail.Hash || next.Seq != 3 {
		t.Fatalf("record does not extend the tail: %+v", recs[0])
	}

	later, _, _ := mustSeal(t, "s", next, t0.Add(5*time.Second), draft(t, "", "a", "note", map[string]any{}))
	if later[0].TS != "2026-11-01T09:00:05.123Z" {
		t.Fatalf("ts = %q", later[0].TS)
	}
}

func TestSealRejectsBadDrafts(t *testing.T) {
	for name, d := range map[string]session.Draft{
		"no type":    {Actor: "a", Data: json.RawMessage(`{}`)},
		"no actor":   {Type: "note", Data: json.RawMessage(`{}`)},
		"nil data":   {Actor: "a", Type: "note"},
		"array data": {Actor: "a", Type: "note", Data: json.RawMessage(`[]`)},
		"dup keys":   {Actor: "a", Type: "note", Data: json.RawMessage(`{"a":1,"a":2}`)},
	} {
		if _, _, _, err := session.Seal("s", session.Tail{}, t0, []session.Draft{d}); !errors.Is(err, session.ErrInvalidRecord) {
			t.Errorf("%s: err = %v, want ErrInvalidRecord", name, err)
		}
	}
	if _, _, _, err := session.Seal("", session.Tail{}, t0, nil); !errors.Is(err, session.ErrInvalidRecord) {
		t.Errorf("empty session id: err = %v", err)
	}
}

func TestVerifierRoundTrip(t *testing.T) {
	lines := sampleChain(t)
	v := session.NewVerifier("ses_1", 0, "")
	for i, l := range lines {
		r, err := v.Next(l)
		if err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		if r.Seq != uint64(i+1) {
			t.Fatalf("seq = %d", r.Seq)
		}
	}
}

func TestHT7_ChainDetectsTampering(t *testing.T) {
	replace := func(lines [][]byte, i int, old, new string) [][]byte {
		out := append([][]byte(nil), lines...)
		s := string(out[i])
		if !strings.Contains(s, old) {
			t.Fatalf("line %d lacks %q: %s", i, old, s)
		}
		out[i] = []byte(strings.Replace(s, old, new, 1))
		return out
	}

	lines := sampleChain(t)
	cases := []struct {
		name  string
		lines [][]byte
		want  session.BreakKind
	}{
		{"modified data", replace(lines, 1, `"hello"`, `"HELLO"`), session.BreakBadHash},
		{"modified actor", replace(lines, 1, `"human:ann"`, `"human:bob"`), session.BreakBadHash},
		{"modified run", replace(lines, 2, `"run_1"`, `"run_2"`), session.BreakBadHash},
		{"modified type", replace(lines, 3, `"llm_turn"`, `"note"`), session.BreakBadHash},
		{"modified ts", replace(lines, 1, `.123Z`, `.124Z`), session.BreakBadHash},
		{"modified hash", replace(lines, 0, `"hash":"sha256:`, `"hash":"sha256:0`), session.BreakBadHash},
		{"modified prev", replace(lines, 1, `"prev":"sha256:`, `"prev":"sha256:0`), session.BreakPrevMismatch},
		{"removed record", append(append([][]byte(nil), lines[:1]...), lines[2:]...), session.BreakSeqGap},
		{"removed first record", lines[1:], session.BreakSeqGap},
		{"reordered pair", [][]byte{lines[0], lines[2], lines[1], lines[3]}, session.BreakSeqGap},
		{"wrong session", replace(lines, 1, `"ses_1"`, `"ses_2"`), session.BreakSessionMismatch},
		{"higher version", replace(lines, 2, `"v":1`, `"v":2`), session.BreakVersion},
		{"not json", [][]byte{[]byte(`{"v":1`)}, session.BreakMalformed},
		{"extra field", replace(lines, 0, `"v":1}`, `"v":1,"zz":true}`), session.BreakMalformed},
		{"non-canonical spacing", replace(lines, 0, `"seq":1,`, `"seq": 1,`), session.BreakMalformed},
		{"data not an object", replace(lines, 1, `"data":{"text":"hello"}`, `"data":[]`), session.BreakMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := verifyAll("ses_1", tc.lines)
			if err == nil {
				t.Fatal("tampering went undetected")
			}
			if got := breakKind(t, err); got != tc.want {
				t.Fatalf("break = %s, want %s (%v)", got, tc.want, err)
			}
		})
	}

	if err := verifyAll("ses_1", lines); err != nil {
		t.Fatalf("untouched chain failed: %v", err)
	}
}

func TestVerifierReportsSeqOfBreak(t *testing.T) {
	lines := sampleChain(t)
	err := verifyAll("ses_1", [][]byte{lines[0], lines[2]})
	var ie *session.IntegrityError
	if !errors.As(err, &ie) || ie.Seq != 2 || ie.Kind != session.BreakSeqGap {
		t.Fatalf("err = %v", err)
	}
}

func TestVerifierAcceptsAnchoredPage(t *testing.T) {
	lines := sampleChain(t)
	recs := make([]session.Record, len(lines))
	v := session.NewVerifier("ses_1", 0, "")
	for i, l := range lines {
		r, err := v.Next(l)
		if err != nil {
			t.Fatal(err)
		}
		recs[i] = r
	}

	page := session.NewVerifier("ses_1", 2, recs[1].Hash)
	for _, l := range lines[2:] {
		if _, err := page.Next(l); err != nil {
			t.Fatalf("anchored page: %v", err)
		}
	}

	wrongAnchor := session.NewVerifier("ses_1", 2, recs[0].Hash)
	_, err := wrongAnchor.Next(lines[2])
	if breakKind(t, err) != session.BreakPrevMismatch {
		t.Fatalf("wrong anchor: %v", err)
	}

	unanchored := session.NewVerifier("ses_1", 2, "")
	if _, err := unanchored.Next(lines[2]); err == nil {
		t.Fatal("page without its anchor hash verified")
	}
}

func TestVerifierDoesNotAdvancePastBrokenLine(t *testing.T) {
	lines := sampleChain(t)
	v := session.NewVerifier("ses_1", 0, "")
	if _, err := v.Next(lines[1]); err == nil {
		t.Fatal("expected a gap")
	}
	if _, err := v.Next(lines[0]); err != nil {
		t.Fatalf("seq 1 after a refused line: %v", err)
	}
}
