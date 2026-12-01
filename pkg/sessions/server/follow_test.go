package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	authzv1 "k8s.io/api/authorization/v1"

	"github.com/morozj01/kaddie/pkg/authn"
	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/sessions/server"
)

type sseEvent struct {
	id, event, data, comment string
}

// sseStream is a real SSE read over a real connection.
type sseStream struct {
	t      testing.TB
	status int
	body   []byte
	events chan sseEvent
	cancel context.CancelFunc
}

func openFollow(t testing.TB, in *instance, user, sid string, headers map[string]string) *sseStream {
	return openFollowAt(t, in, user, sid, "", headers)
}

func openFollowAt(t testing.TB, in *instance, user, sid, query string, headers map[string]string) *sseStream {
	t.Helper()
	r := humanReq(t, user, "GET", "/v1/sessions/"+sid+"/follow"+query)
	for k, v := range headers {
		r.headers[k] = v
	}
	ctx, cancel := context.WithCancel(context.Background())
	hr, err := http.NewRequestWithContext(ctx, r.method, in.base+r.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	hr.Header.Set("Authorization", "Bearer "+r.token)
	for k, v := range r.headers {
		hr.Header.Set(k, v)
	}
	res, err := in.http.Do(hr) //nolint:bodyclose // closed below, or by the reader goroutine.
	if err != nil {
		cancel()
		t.Fatalf("follow: %v", err)
	}
	s := &sseStream{t: t, status: res.StatusCode, events: make(chan sseEvent, 4096), cancel: cancel}
	t.Cleanup(s.close)
	if res.StatusCode != http.StatusOK {
		s.body, _ = io.ReadAll(res.Body)
		res.Body.Close()
		close(s.events)
		return s
	}
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	go func() {
		defer close(s.events)
		defer res.Body.Close()
		br := bufio.NewReader(res.Body)
		var ev sseEvent
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if ev != (sseEvent{}) {
					s.events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, ":"):
				s.events <- sseEvent{comment: strings.TrimSpace(line[1:])}
			case strings.HasPrefix(line, "id: "):
				ev.id = line[4:]
			case strings.HasPrefix(line, "event: "):
				ev.event = line[7:]
			case strings.HasPrefix(line, "data: "):
				ev.data = line[6:]
			}
		}
	}()
	return s
}

func (s *sseStream) close() { s.cancel() }

func (s *sseStream) code() string {
	s.t.Helper()
	return resp{Body: s.body}.code(s.t)
}

func (s *sseStream) next() (sseEvent, bool) {
	s.t.Helper()
	select {
	case ev, ok := <-s.events:
		return ev, ok
	case <-time.After(15 * time.Second):
		s.t.Fatal("timed out waiting for an event")
		return sseEvent{}, false
	}
}

// expect returns the next event that is not a keepalive and fails unless it is kind.
func (s *sseStream) expect(kind string) sseEvent {
	s.t.Helper()
	for {
		ev, ok := s.next()
		if !ok {
			s.t.Fatalf("stream closed while waiting for %s", kind)
		}
		if ev.comment != "" {
			continue
		}
		if ev.event != kind {
			s.t.Fatalf("got %+v while waiting for %s", ev, kind)
		}
		return ev
	}
}

// records reads until n records have arrived, skipping summaries, and returns their seqs.
func (s *sseStream) records(n int) []uint64 {
	s.t.Helper()
	var seqs []uint64
	for len(seqs) < n {
		ev, ok := s.next()
		if !ok {
			s.t.Fatalf("stream closed after %d of %d records", len(seqs), n)
		}
		switch ev.event {
		case "record":
			seq, err := strconv.ParseUint(ev.id, 10, 64)
			if err != nil {
				s.t.Fatalf("record id %q", ev.id)
			}
			var rec session.Record
			if err := json.Unmarshal([]byte(ev.data), &rec); err != nil || rec.Seq != seq {
				s.t.Fatalf("record data %q for id %d", ev.data, seq)
			}
			seqs = append(seqs, seq)
		case "end":
			s.t.Fatalf("stream ended (%s) after %d of %d records", ev.data, len(seqs), n)
		}
	}
	return seqs
}

// end reads to the end event and returns its reason, then expects the stream to close.
func (s *sseStream) end() (reason string, recordSeqs []uint64) {
	s.t.Helper()
	for {
		ev, ok := s.next()
		if !ok {
			s.t.Fatal("stream closed without an end event")
		}
		switch ev.event {
		case "record":
			seq, _ := strconv.ParseUint(ev.id, 10, 64)
			recordSeqs = append(recordSeqs, seq)
		case "end":
			var d struct {
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal([]byte(ev.data), &d); err != nil {
				s.t.Fatalf("end data %q", ev.data)
			}
			if _, more := s.next(); more {
				s.t.Fatal("events after end")
			}
			return d.Reason, recordSeqs
		}
	}
}

func followStatus(t testing.TB, in *instance, user, sid string) int {
	s := openFollow(t, in, user, sid, nil)
	defer s.close()
	return s.status
}

func contiguous(t testing.TB, seqs []uint64, from, to uint64) {
	t.Helper()
	if uint64(len(seqs)) != to-from+1 {
		t.Fatalf("got seqs %v, want %d..%d", seqs, from, to)
	}
	for i, seq := range seqs {
		if seq != from+uint64(i) {
			t.Fatalf("got seqs %v, want %d..%d", seqs, from, to)
		}
	}
}

func TestFollowSession_ReplaysThenStreamsLiveWithoutGapOrDuplicate(t *testing.T) {
	in := newEnv(t).newInstance()
	c := in.startAndClaim("live")
	if r := in.appendRecords(c, 1, note("a"), note("b"), note("c")); r.Status != http.StatusOK {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	const batches = 40
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range batches {
			r, err := in.tryDo(req{method: "POST", path: "/v1/agent/runs/" + c.RunID + "/records", token: agentToken, lease: c.LeaseToken,
				body: map[string]any{"batchSeq": i + 2, "records": []map[string]any{note(fmt.Sprintf("live %d", i))}}})
			if err != nil || r.Status != http.StatusOK {
				t.Errorf("append %d: %v %d", i, err, r.Status)
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	s := openFollow(t, in, "ann", c.SessionID, nil)
	wg.Wait()

	total := uint64(len(in.env.transcript(c.SessionID)))
	var seqs []uint64
	for uint64(len(seqs)) < total {
		seqs = append(seqs, s.records(1)...)
	}
	contiguous(t, seqs, 1, total)

	if r := in.end(c, "Completed"); r.Status != http.StatusOK {
		t.Fatalf("end: %d", r.Status)
	}
	s.records(1)
	var sum session.Summary
	for {
		ev := s.expect("summary")
		if err := json.Unmarshal([]byte(ev.data), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.LastRun != nil {
			break
		}
	}
	if sum.CurrentRun != nil || sum.LastRun.Outcome != session.OutcomeCompleted || strings.Contains(sumJSON(sum), "leaseTokenHash") {
		t.Fatalf("summary event %+v", sum)
	}
}

func sumJSON(s session.Summary) string { b, _ := json.Marshal(s); return string(b) }

func TestFollowSession_FromSeqIsExclusiveAndLastEventIDOverridesIt(t *testing.T) {
	in := newEnv(t).newInstance()
	c := in.startAndClaim("reconnect")
	in.appendRecords(c, 1, note("1"), note("2"), note("3"))
	total := uint64(len(in.env.transcript(c.SessionID)))

	s := openFollowAt(t, in, "ann", c.SessionID, "?fromSeq=2", nil)
	contiguous(t, s.records(int(total-2)), 3, total)
	s.close()

	s = openFollow(t, in, "ann", c.SessionID, nil)
	first := s.records(3)
	contiguous(t, first, 1, 3)
	lastSeen := first[2]
	s.close()

	in.appendRecords(c, 2, note("while away 1"), note("while away 2"))
	in.appendRecords(c, 3, note("while away 3"))
	total = uint64(len(in.env.transcript(c.SessionID)))

	s = openFollowAt(t, in, "ann", c.SessionID, "?fromSeq=0", map[string]string{"Last-Event-ID": strconv.FormatUint(lastSeen, 10)})
	contiguous(t, s.records(int(total-lastSeen)), lastSeen+1, total)

	if r := openFollowAt(t, in, "ann", c.SessionID, "", map[string]string{"Last-Event-ID": "abc"}); r.status != http.StatusBadRequest {
		t.Fatalf("bad Last-Event-ID: %d", r.status)
	}
	if r := openFollowAt(t, in, "ann", "ses_missing", "", nil); r.status != http.StatusNotFound {
		t.Fatalf("unknown session: %d", r.status)
	}
}

func TestFollowSession_QuotaExceededForThe21stStreamOfOneUser(t *testing.T) {
	in := newEnv(t).newInstance()
	sid := in.seed("quota")
	gauge := func() float64 { return testutil.ToFloat64(in.Srv.Metrics.FollowStreams) }

	var open []*sseStream
	for range 20 {
		s := openFollow(t, in, "ann", sid, nil)
		if s.status != http.StatusOK {
			t.Fatalf("stream %d: %d", len(open)+1, s.status)
		}
		s.expect("summary")
		open = append(open, s)
	}
	if g := gauge(); g != 20 {
		t.Fatalf("follow_streams gauge %v, want 20", g)
	}
	over := openFollow(t, in, "ann", sid, nil)
	if over.status != http.StatusTooManyRequests || over.code() != "QuotaExceeded" {
		t.Fatalf("21st stream: %d %s", over.status, over.body)
	}
	if bob := openFollow(t, in, "bob", sid, nil); bob.status != http.StatusOK {
		t.Fatalf("another user's stream: %d", bob.status)
	}
	open[0].close()
	waitUntil(t, "a slot to free", func() bool {
		s := openFollow(t, in, "ann", sid, nil)
		return s.status == http.StatusOK
	})
}

func TestFollowSession_QuotaExceededWhenTheServerIsFull(t *testing.T) {
	in := newEnv(t).newInstance().withRead(server.ReadConfig{MaxStreams: 2})
	sid := in.seed("full")
	for _, u := range []string{"ann", "bob"} {
		if s := openFollow(t, in, u, sid, nil); s.status != http.StatusOK {
			t.Fatalf("%s: %d", u, s.status)
		}
	}
	if s := openFollow(t, in, "cat", sid, nil); s.status != http.StatusTooManyRequests || s.code() != "QuotaExceeded" {
		t.Fatalf("third stream: %d %s", s.status, s.body)
	}
}

func TestFollowSession_GaugeFallsWhenAStreamEnds(t *testing.T) {
	in := newEnv(t).newInstance()
	sid := in.seed("gauge")
	gauge := func() float64 { return testutil.ToFloat64(in.Srv.Metrics.FollowStreams) }
	s := openFollow(t, in, "ann", sid, nil)
	s.expect("summary")
	if gauge() != 1 {
		t.Fatalf("gauge %v", gauge())
	}
	s.close()
	waitUntil(t, "gauge to fall", func() bool { return gauge() == 0 })
}

// stalledWriter is a client that stopped reading: its first write never
// returns until release is closed.
type stalledWriter struct {
	mu      sync.Mutex
	header  http.Header
	buf     bytes.Buffer
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *stalledWriter) Header() http.Header { return w.header }
func (w *stalledWriter) WriteHeader(int)     {}
func (w *stalledWriter) Flush()              {}
func (w *stalledWriter) Write(b []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(b)
}

func TestFollowSession_StalledReaderIsEndedWithSlowConsumerAndLosesNothing(t *testing.T) {
	in := newEnv(t).newInstance().withRead(server.ReadConfig{BufferRecords: 3})
	c := in.startAndClaim("stall")
	in.appendRecords(c, 1, note("before"))

	w := &stalledWriter{header: http.Header{}, started: make(chan struct{}), release: make(chan struct{})}
	r := httptest.NewRequest("GET", "/v1/sessions/"+c.SessionID+"/follow", nil)
	hr := humanReq(t, "ann", "GET", "")
	r.Header.Set("Authorization", "Bearer "+hr.token)
	r.Header.Set(authn.AssertionHeader, hr.headers[authn.AssertionHeader])
	done := make(chan struct{})
	go func() { defer close(done); in.Srv.Handler().ServeHTTP(w, r) }()
	select {
	case <-w.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream never wrote")
	}

	in.appendRecords(c, 2, note("1"), note("2"), note("3"), note("4"), note("5"))
	close(w.release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream did not end")
	}

	total := uint64(len(in.env.transcript(c.SessionID)))
	var seqs []uint64
	var ended string
	for _, block := range strings.Split(w.buf.String(), "\n\n") {
		switch {
		case strings.Contains(block, "event: record"):
			for _, l := range strings.Split(block, "\n") {
				if id, ok := strings.CutPrefix(l, "id: "); ok {
					n, _ := strconv.ParseUint(id, 10, 64)
					seqs = append(seqs, n)
				}
			}
		case strings.Contains(block, "event: end"):
			ended = block
		}
	}
	if !strings.Contains(ended, `"reason":"SlowConsumer"`) {
		t.Fatalf("end event %q in %q", ended, w.buf.String())
	}
	contiguous(t, seqs, 1, total)
}

func TestFollowSession_KeepaliveCommentsArriveOnTheConfiguredInterval(t *testing.T) {
	in := newEnv(t).newInstance().withRead(server.ReadConfig{Keepalive: 50 * time.Millisecond})
	sid := in.seed("quiet")
	s := openFollow(t, in, "ann", sid, nil)
	s.records(1)

	var at []time.Time
	deadline := time.After(10 * time.Second)
	for len(at) < 5 {
		select {
		case ev := <-s.events:
			if ev.comment == "keepalive" {
				at = append(at, time.Now())
			}
		case <-deadline:
			t.Fatalf("only %d keepalives", len(at))
		}
	}
	if span := at[len(at)-1].Sub(at[0]); span < 4*40*time.Millisecond || span > 4*500*time.Millisecond {
		t.Fatalf("4 intervals of 50 ms took %v", span)
	}
}

func TestFollowSession_NamespaceGrowthPastTheViewersAccessEndsWithVisibilityLost(t *testing.T) {
	for name, grow := range map[string]map[string]any{
		"a new namespace":     toolCall([]string{"a", "b"}, false),
		"cluster wide access": toolCall([]string{"a"}, true),
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			g := e.useGrants()
			g.set("ann", "a")
			g.set("both", "a", "b", "")
			in := e.newInstance()
			c := in.startAndClaim("grow")
			in.appendRecords(c, 1, toolCall([]string{"a"}, false))

			existing := len(in.env.transcript(c.SessionID))
			ann := openFollow(t, in, "ann", c.SessionID, nil)
			both := openFollow(t, in, "both", c.SessionID, nil)
			ann.records(existing)
			both.records(existing)

			r := in.appendRecords(c, 2, grow)
			if r.Status != http.StatusOK {
				t.Fatalf("%d %s", r.Status, r.Body)
			}
			var res struct{ FirstSeq uint64 }
			r.json(t, &res)

			reason, sent := ann.end()
			if reason != "VisibilityLost" {
				t.Fatalf("ann's stream ended with %q", reason)
			}
			for _, seq := range sent {
				if seq >= res.FirstSeq {
					t.Fatalf("record %d, which widened the session, reached a viewer who may not see it", seq)
				}
			}
			contiguous(t, both.records(1), res.FirstSeq, res.FirstSeq)

			if r, _ := in.get("ann", c.SessionID, ""); r.code(t) != "VisibilityDenied" {
				t.Fatalf("GetSession after growth: %d %s", r.Status, r.Body)
			}
		})
	}
}

// A record committed while the stream checks visibility is past the summary
// that check approved. Here it widens the session to a namespace the viewer
// cannot read, so the replay must stop at the checked summary and the stream
// end VisibilityLost without sending it.
func TestFollowSession_ReplaySendsNothingCommittedAfterItsVisibilityCheck(t *testing.T) {
	e := newEnv(t)
	g := e.useGrants()
	g.set("onlya", "a")
	in := e.newInstance()
	c := in.startAndClaim("hello")
	if r := in.appendRecords(c, 1, toolCall([]string{"a"}, false)); r.Status != http.StatusOK {
		t.Fatalf("append: %d %s", r.Status, r.Body)
	}
	checked := uint64(len(in.env.transcript(c.SessionID)))

	checking, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.access.Decide = func(spec authzv1.SubjectAccessReviewSpec) (bool, error) {
		if a := spec.ResourceAttributes; spec.User == "onlya" && a.Resource == "pods" && a.Namespace == "a" {
			once.Do(func() {
				close(checking)
				<-release
			})
		}
		return g.decide(spec)
	}
	opened := make(chan *sseStream, 1)
	go func() { opened <- openFollow(t, in, "onlya", c.SessionID, nil) }()
	select {
	case <-checking:
	case <-time.After(10 * time.Second):
		t.Fatal("the visibility check never ran")
	}
	if r := in.appendRecords(c, 2, toolCall([]string{"secret"}, false), note("SECRET-POD-LOG")); r.Status != http.StatusOK {
		t.Fatalf("append: %d %s", r.Status, r.Body)
	}
	close(release)

	s := <-opened
	if s.status != http.StatusOK {
		t.Fatalf("follow: %d %s", s.status, s.body)
	}
	reason, sent := s.end()
	if reason != server.EndVisibilityLost {
		t.Fatalf("stream ended with %q", reason)
	}
	contiguous(t, sent, 1, checked)
}

func TestFollowSession_DeleteEndsOpenStreamsWithDeleted(t *testing.T) {
	in := newEnv(t).newInstance()
	sid := in.seed("doomed")
	s := openFollow(t, in, "ann", sid, nil)
	s.records(1)
	if err := in.J.Delete(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	if reason, _ := s.end(); reason != "Deleted" {
		t.Fatalf("ended with %q", reason)
	}
	if r, _ := in.get("ann", sid, ""); r.Status != http.StatusNotFound {
		t.Fatalf("deleted session still served: %d", r.Status)
	}
}

func TestFollowSession_ShutdownEndsOpenStreamsWithServerShutdown(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	sid := a.seed("shutdown", note("x"))
	s := openFollow(t, a.instance, "ann", sid, nil)
	s.records(1)

	a.cancel()
	if reason, _ := s.end(); reason != "ServerShutdown" {
		t.Fatalf("ended with %q", reason)
	}
	if err := a.wait(); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestFollowSession_LosingTheLeaseEndsOpenStreamsWithLeaderLost(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	sid := a.seed("lost", note("x"))
	s := openFollow(t, a.instance, "ann", sid, nil)
	s.records(1)

	go func() { _ = a.kill() }()
	if reason, _ := s.end(); reason != "LeaderLost" {
		t.Fatalf("ended with %q", reason)
	}
}

func TestFollowSession_StreamsRefusedOnceTheServerHasHandedOver(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	sid := a.seed("late", note("x"))
	a.app.Server().EndFollows(server.EndServerShutdown)
	if s := openFollow(t, a.instance, "ann", sid, nil); s.status != http.StatusServiceUnavailable || s.code() != "NotLeader" {
		t.Fatalf("%d %s", s.status, s.body)
	}
}
