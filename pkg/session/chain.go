package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/morozj01/kaddie/pkg/canonicaljson"
)

const (
	tsLayout   = "2006-01-02T15:04:05.000Z"
	hashPrefix = "sha256:"
)

func marshalCanonical(v any) ([]byte, error) { return canonicaljson.Marshal(v) }

// Tail is the chain position after the last stored record. The zero value is
// an empty session.
type Tail struct {
	Seq  uint64
	Hash string
	TS   time.Time
}

// Tail returns the chain position after r.
func (r Record) Tail() (Tail, error) {
	ts, err := time.Parse(tsLayout, r.TS)
	if err != nil {
		return Tail{}, fmt.Errorf("%w: ts %q: %w", ErrInvalidRecord, r.TS, err)
	}
	return Tail{Seq: r.Seq, Hash: r.Hash, TS: ts}, nil
}

// canonicalObject returns the canonical form of data, which must be a JSON object.
func canonicalObject(data json.RawMessage) (json.RawMessage, error) {
	canon, err := canonicaljson.Transform(data)
	if err != nil {
		return nil, fmt.Errorf("%w: data: %w", ErrInvalidRecord, err)
	}
	if canon[0] != '{' {
		return nil, fmt.Errorf("%w: data must be a JSON object", ErrInvalidRecord)
	}
	return canon, nil
}

// hashInput is the record without its hash field.
type hashInput struct {
	V       int             `json:"v"`
	Seq     uint64          `json:"seq"`
	TS      string          `json:"ts"`
	Session string          `json:"session"`
	Run     string          `json:"run"`
	Actor   string          `json:"actor"`
	Type    string          `json:"type"`
	Prev    string          `json:"prev"`
	Data    json.RawMessage `json:"data"`
}

func computeHash(r Record) (string, error) {
	b, err := marshalCanonical(hashInput{
		V: r.V, Seq: r.Seq, TS: r.TS, Session: r.Session, Run: r.Run,
		Actor: r.Actor, Type: r.Type, Prev: r.Prev, Data: r.Data,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hashPrefix + hex.EncodeToString(sum[:]), nil
}

// Seal turns drafts into chained records and their stored lines. Each line is
// the canonical JSON of the whole record. Every record gets
// ts = max(now, tail.TS) at millisecond precision, so time never runs backwards.
func Seal(sessionID string, tail Tail, now time.Time, drafts []Draft) ([]Record, [][]byte, Tail, error) {
	if sessionID == "" {
		return nil, nil, tail, fmt.Errorf("%w: empty session id", ErrInvalidRecord)
	}
	ts := now.UTC().Truncate(time.Millisecond)
	if prev := tail.TS.UTC().Truncate(time.Millisecond); prev.After(ts) {
		ts = prev
	}
	tsText := ts.Format(tsLayout)

	records := make([]Record, 0, len(drafts))
	lines := make([][]byte, 0, len(drafts))
	cur := tail
	for i, d := range drafts {
		if d.Type == "" || d.Actor == "" {
			return nil, nil, tail, fmt.Errorf("%w: draft %d needs a type and an actor", ErrInvalidRecord, i)
		}
		data, err := canonicalObject(d.Data)
		if err != nil {
			return nil, nil, tail, fmt.Errorf("draft %d: %w", i, err)
		}
		r := Record{
			V: SchemaVersion, Seq: cur.Seq + 1, TS: tsText, Session: sessionID,
			Run: d.Run, Actor: d.Actor, Type: d.Type, Prev: cur.Hash, Data: data,
		}
		if r.Hash, err = computeHash(r); err != nil {
			return nil, nil, tail, fmt.Errorf("draft %d: %w", i, err)
		}
		line, err := marshalCanonical(r)
		if err != nil {
			return nil, nil, tail, fmt.Errorf("draft %d: %w", i, err)
		}
		records = append(records, r)
		lines = append(lines, line)
		cur = Tail{Seq: r.Seq, Hash: r.Hash, TS: ts}
	}
	return records, lines, cur, nil
}

// Verifier checks consecutive stored lines of one session.
type Verifier struct {
	session string
	seq     uint64
	hash    string
}

// NewVerifier starts a verifier at the position after afterSeq. For a page
// that starts at seq n > 1, afterSeq is n-1 and prevHash the hash of that line.
func NewVerifier(sessionID string, afterSeq uint64, prevHash string) *Verifier {
	return &Verifier{session: sessionID, seq: afterSeq, hash: prevHash}
}

// Next verifies the next line and returns its record. An error wraps
// ErrIntegrity; the verifier does not advance past a broken line.
func (v *Verifier) Next(line []byte) (Record, error) {
	want := v.seq + 1
	canon, err := canonicaljson.Transform(line)
	if err != nil {
		return Record{}, integrityErr(BreakMalformed, want, "%v", err)
	}
	var head struct {
		V int `json:"v"`
	}
	if err := json.Unmarshal(canon, &head); err != nil {
		return Record{}, integrityErr(BreakMalformed, want, "%v", err)
	}
	if head.V > SchemaVersion {
		return Record{}, integrityErr(BreakVersion, want, "schema version %d is newer than %d", head.V, SchemaVersion)
	}
	var r Record
	dec := json.NewDecoder(bytes.NewReader(canon))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Record{}, integrityErr(BreakMalformed, want, "%v", err)
	}
	if again, err := marshalCanonical(r); err != nil || !bytes.Equal(again, line) {
		return Record{}, integrityErr(BreakMalformed, want, "line is not the canonical form of a record")
	}
	if r.V < 1 {
		return Record{}, integrityErr(BreakMalformed, want, "schema version %d", r.V)
	}
	if _, err := canonicalObject(r.Data); err != nil {
		return Record{}, integrityErr(BreakMalformed, want, "%v", err)
	}
	if _, err := time.Parse(tsLayout, r.TS); err != nil {
		return Record{}, integrityErr(BreakMalformed, want, "ts %q", r.TS)
	}
	if r.Seq != want {
		return Record{}, integrityErr(BreakSeqGap, want, "got seq %d", r.Seq)
	}
	if r.Session != v.session {
		return Record{}, integrityErr(BreakSessionMismatch, want, "record belongs to session %q", r.Session)
	}
	if r.Prev != v.hash {
		return Record{}, integrityErr(BreakPrevMismatch, want, "prev %q, want %q", r.Prev, v.hash)
	}
	sum, err := computeHash(r)
	if err != nil {
		return Record{}, integrityErr(BreakMalformed, want, "%v", err)
	}
	if sum != r.Hash {
		return Record{}, integrityErr(BreakBadHash, want, "hash does not match record content")
	}
	v.seq, v.hash = r.Seq, r.Hash
	return r, nil
}
