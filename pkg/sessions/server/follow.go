package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/morozj01/kaddie/pkg/authn"
	"github.com/morozj01/kaddie/pkg/canonicaljson"
	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/session/queue"
	"github.com/morozj01/kaddie/pkg/sessions/journal"
)

// FollowSession (Session Store §8.4, §11.3). A stream replays the records
// after fromSeq from the store, then follows the journal's commits. The replay
// reads only through the lastSeq of a summary that passed the visibility
// check; to go further it re-reads the summary and checks it again whenever
// the scope grew, as the live loop does with each queued summary. The stream
// is registered with the hub before the first summary is read, so a record
// committed during the replay is queued and one the replay already sent is
// skipped by seq: no gap and no duplicate across the switch.

// Reasons a stream ends, as the `end` event reports them.
const (
	EndVisibilityLost = "VisibilityLost"
	EndDeleted        = "Deleted"
	EndLeaderLost     = "LeaderLost"
	EndServerShutdown = "ServerShutdown"
	EndSlowConsumer   = "SlowConsumer"
)

const (
	// streamWriteTimeout bounds one write to a client that stopped reading.
	streamWriteTimeout = 30 * time.Second
	// endWait bounds how long EndFollows waits for streams to send their end event.
	endWait = 2 * time.Second
)

var errStreamQuota = fmt.Errorf("%w: too many follow streams", queue.ErrBudget)

// EndFollows ends every open follow stream with reason, waits briefly for each
// to send its end event, and refuses new streams. The app calls it before it
// closes the API listener.
func (s *Server) EndFollows(reason string) { s.reads.hub.endAll(reason) }

type followHub struct {
	cfg     ReadConfig
	metrics *Metrics

	mu        sync.Mutex
	closed    bool
	perUser   map[string]int
	total     int
	bySession map[string]map[*stream]struct{}
}

func newFollowHub(cfg ReadConfig, m *Metrics) *followHub {
	return &followHub{cfg: cfg, metrics: m, perUser: map[string]int{}, bySession: map[string]map[*stream]struct{}{}}
}

// join registers a stream for user on sid, or refuses it with QuotaExceeded.
func (h *followHub) join(user, sid string) (*stream, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.closed:
		return nil, ErrNotLeader
	case h.perUser[user] >= h.cfg.MaxStreamsPerUser || h.total >= h.cfg.MaxStreams:
		return nil, errStreamQuota
	}
	st := &stream{sid: sid, user: user, limit: h.cfg.BufferRecords, wake: make(chan struct{}, 1), exited: make(chan struct{})}
	h.perUser[user]++
	h.total++
	if h.bySession[sid] == nil {
		h.bySession[sid] = map[*stream]struct{}{}
	}
	h.bySession[sid][st] = struct{}{}
	h.metrics.follows(1)
	return st, nil
}

func (h *followHub) leave(st *stream) {
	h.mu.Lock()
	delete(h.bySession[st.sid], st)
	if len(h.bySession[st.sid]) == 0 {
		delete(h.bySession, st.sid)
	}
	if h.perUser[st.user]--; h.perUser[st.user] <= 0 {
		delete(h.perUser, st.user)
	}
	h.total--
	h.mu.Unlock()
	h.metrics.follows(-1)
	close(st.exited)
}

// commit is the journal observer: it runs under the session's mutex, so it
// only queues.
func (h *followHub) commit(c journal.Commit) {
	h.mu.Lock()
	streams := make([]*stream, 0, len(h.bySession[c.Session]))
	for st := range h.bySession[c.Session] {
		streams = append(streams, st)
	}
	h.mu.Unlock()
	for _, st := range streams {
		if c.Deleted {
			st.finish(EndDeleted)
		} else {
			st.push(c)
		}
	}
}

func (h *followHub) endAll(reason string) {
	h.mu.Lock()
	h.closed = true
	var all []*stream
	for _, m := range h.bySession {
		for st := range m {
			all = append(all, st)
		}
	}
	h.mu.Unlock()
	for _, st := range all {
		st.finish(reason)
	}
	deadline := time.NewTimer(endWait)
	defer deadline.Stop()
	for _, st := range all {
		select {
		case <-st.exited:
		case <-deadline.C:
			return
		}
	}
}

// stream is the queue between the journal and one client. Its writers never block.
type stream struct {
	sid, user string
	limit     int
	wake      chan struct{}
	exited    chan struct{}

	mu     sync.Mutex
	recs   []session.Record
	sum    *session.Summary
	reason string
}

func (st *stream) notify() {
	select {
	case st.wake <- struct{}{}:
	default:
	}
}

// push queues a commit's records and its summary. Overflowing the buffer ends
// the stream; what was queued before is still delivered.
func (st *stream) push(c journal.Commit) {
	st.mu.Lock()
	if st.reason == "" {
		if len(st.recs)+len(c.Records) > st.limit {
			st.reason = EndSlowConsumer
		} else {
			st.recs = append(st.recs, c.Records...)
			sum := c.Summary
			st.sum = &sum
		}
	}
	st.mu.Unlock()
	st.notify()
}

// finish records why the stream ends; the first reason stays.
func (st *stream) finish(reason string) {
	st.mu.Lock()
	if st.reason == "" {
		st.reason = reason
	}
	st.mu.Unlock()
	st.notify()
}

func (st *stream) take() (recs []session.Record, sum *session.Summary, reason string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	recs, sum, reason = st.recs, st.sum, st.reason
	st.recs, st.sum = nil, nil
	return recs, sum, reason
}

// followFrom is the seq to start after: Last-Event-ID wins over fromSeq.
func followFrom(r *http.Request) (uint64, error) {
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return 0, invalid("Last-Event-ID must be a seq")
		}
		return n, nil
	}
	return uintParam(r.URL.Query(), "fromSeq", 0)
}

// summaryChanged is the test for a `summary` event: a change of run state,
// follow-up, outcome, scope or integrity.
func summaryChanged(prev, cur *session.Summary) bool {
	if prev == nil {
		return true
	}
	a, b := prev.CurrentRun, cur.CurrentRun
	switch {
	case (a == nil) != (b == nil):
		return true
	case a != nil && (a.ID != b.ID || a.State != b.State || a.Attempt != b.Attempt):
		return true
	case (prev.LastRun == nil) != (cur.LastRun == nil):
		return true
	case prev.LastRun != nil && prev.LastRun.ID != cur.LastRun.ID:
		return true
	}
	return prev.FollowUpPending != cur.FollowUpPending || prev.ClusterWide != cur.ClusterWide ||
		prev.Integrity != cur.Integrity || !slices.Equal(prev.Namespaces, cur.Namespaces)
}

func (a *readAPI) followSession(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	from, err := followFrom(r)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	if _, err := a.s.Journal.Summary(id); err != nil {
		return err
	}
	st, err := a.hub.join(p.Human.Username, id)
	if err != nil {
		return err
	}
	defer a.hub.leave(st)
	sum, err := a.s.Journal.Summary(id)
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := a.visible(ctx, p, sum); err != nil {
		return err
	}
	checked := scopeOf(sum)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	write := func(format string, args ...any) error {
		_ = rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
		if _, err := fmt.Fprintf(w, format, args...); err != nil { //nolint:gosec // G705: a frame holds canonical JSON and fixed text, served as text/event-stream.
			return err
		}
		if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		return nil
	}
	end := func(reason string) { _ = write("event: end\ndata: {\"reason\":%q}\n\n", reason) }
	// stillVisible re-runs the check on s when s reaches beyond what was
	// checked, and ends the stream with VisibilityLost on a denial.
	stillVisible := func(s session.Summary) bool {
		if !grew(checked, s) {
			return true
		}
		if err := a.visible(ctx, p, s); err != nil {
			if ctx.Err() == nil {
				end(EndVisibilityLost)
			}
			return false
		}
		checked = scopeOf(s)
		return true
	}
	sendSummary := func(s session.Summary) error {
		b, _ := json.Marshal(redact(s))
		return write("event: summary\ndata: %s\n\n", b)
	}

	last := from
	lastSummary := &sum
	if sendSummary(sum) != nil {
		return nil
	}
	through := sum.LastSeq
	for {
		page, err := a.s.Journal.Read(ctx, id, last+1, through, 0, readPageBytes)
		switch {
		case errors.Is(err, journal.ErrNotFound):
			end(EndDeleted)
			return nil
		case err != nil:
			a.s.Log.Warn("follow replay failed", "sessionId", id, "error", err.Error())
			return nil
		}
		for i, rec := range page.Records {
			if write("id: %d\nevent: record\ndata: %s\n\n", rec.Seq, page.Lines[i]) != nil {
				return nil
			}
		}
		last = page.NextSeq - 1
		if page.More {
			continue
		}
		cur, err := a.s.Journal.Summary(id)
		if err != nil {
			end(EndDeleted)
			return nil
		}
		if cur.LastSeq <= through {
			break
		}
		if !stillVisible(cur) {
			return nil
		}
		through = cur.LastSeq
	}
	st.notify()

	ticker := time.NewTicker(a.cfg.Keepalive)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if write(": keepalive\n\n") != nil {
				return nil
			}
			continue
		case <-st.wake:
		}
		recs, sum, reason := st.take()
		if sum != nil && !stillVisible(*sum) {
			return nil
		}
		for _, rec := range recs {
			if rec.Seq <= last {
				continue
			}
			line, err := canonicaljson.Marshal(rec)
			if err != nil || write("id: %d\nevent: record\ndata: %s\n\n", rec.Seq, line) != nil {
				return nil
			}
			last = rec.Seq
		}
		if sum != nil && summaryChanged(lastSummary, sum) {
			if sendSummary(*sum) != nil {
				return nil
			}
			lastSummary = sum
		}
		if reason != "" {
			end(reason)
			return nil
		}
	}
}
