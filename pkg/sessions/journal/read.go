package journal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/sessionstore"
)

// Page is one verified page of a session's records.
type Page struct {
	Records []session.Record
	// Lines are the stored lines of Records, byte for byte.
	Lines [][]byte
	// NextSeq is the seq to ask for next: one past the store position of the
	// last line read, which a broken transcript's line content cannot move.
	NextSeq   uint64
	More      bool
	Integrity session.Integrity
}

func peekPrev(line []byte) string {
	var h struct {
		Prev string `json:"prev"`
	}
	_ = json.Unmarshal(line, &h)
	return h.Prev
}

// scan reads the lines at store positions fromSeq..through and verifies the
// chain. A page starting after seq 1 reads the line before it to anchor the
// chain (§11.4). visit gets each line's position, which is its seq unless the
// transcript is broken. After a break the remaining lines are still visited,
// decoded without verification (a line that does not decode is visited as a
// zero Record), and the first break is returned. visit returns false to stop.
// The returned tip is the last line read, the anchor included.
func (j *Journal) scan(ctx context.Context, id string, fromSeq, through uint64, visit func(pos uint64, r session.Record, line []byte) bool) (tip, error) {
	fromSeq = max(fromSeq, 1)
	anchored := fromSeq >= 2
	var readFrom uint64
	if anchored {
		readFrom = fromSeq - 2
	}
	var broke error
	var last tip
	err := j.timed("read", func() error {
		it, err := j.store.Read(ctx, sessionstore.SessionID(id), readFrom)
		if err != nil {
			return err
		}
		defer it.Close()
		var v *session.Verifier
		for i := uint64(0); it.Next(); i++ {
			pos := readFrom + i + 1
			if pos > through {
				return nil
			}
			line := it.Line()
			isAnchor := anchored && i == 0
			var rec session.Record
			if broke == nil {
				if v == nil {
					if anchored {
						v = session.NewVerifier(id, readFrom, peekPrev(line))
					} else {
						v = session.NewVerifier(id, 0, "")
					}
				}
				r, verr := v.Next(line)
				if verr == nil {
					last = tip{pos: pos, hash: r.Hash}
					if !isAnchor && !visit(pos, r, line) {
						return nil
					}
					continue
				}
				broke = verr
			}
			if err := json.Unmarshal(line, &rec); err != nil {
				rec = session.Record{}
			}
			last = tip{pos: pos, hash: rec.Hash}
			if !isAnchor && !visit(pos, rec, line) {
				return nil
			}
		}
		return it.Err()
	})
	switch {
	case errors.Is(err, sessionstore.ErrCorrupt):
		return last, fmt.Errorf("%w: %w", session.ErrIntegrity, err)
	case err != nil:
		return tip{}, fmt.Errorf("%w: read: %w", ErrStoreUnavailable, err)
	}
	return last, broke
}

// tip is a line a scan read: its store position and the hash it carries.
type tip struct {
	pos  uint64
	hash string
}

// Read returns one page of a session's records from fromSeq through
// throughSeq: at most maxRecords and maxBytes (zero means no limit) but always
// at least one record when any is left. It never returns a record past the
// committed lastSeq, and a throughSeq of zero means that lastSeq: a line whose
// append is still unconfirmed (§11.1 step 6) is not part of the session yet.
// The chain is verified, and a read that reaches the committed lastSeq checks
// that the line there exists and carries the summary's lastHash, so a
// truncated tail is a break too. On a break the
// session is marked IntegrityFailed and the data is still returned.
func (j *Journal) Read(ctx context.Context, sid string, fromSeq, throughSeq uint64, maxRecords, maxBytes int) (Page, error) {
	e := j.lookup(sid)
	if e == nil {
		return Page{}, ErrNotFound
	}
	fromSeq = max(fromSeq, 1)
	e.sumMu.Lock()
	committed, lastHash := e.view.LastSeq, e.view.LastHash
	e.sumMu.Unlock()
	through := committed
	if throughSeq > 0 {
		through = min(throughSeq, committed)
	}
	page := Page{NextSeq: fromSeq}
	size := 0
	end, broke := j.scan(ctx, sid, fromSeq, through, func(pos uint64, r session.Record, line []byte) bool {
		if r.Seq == 0 {
			page.NextSeq = pos + 1
			return true
		}
		if len(page.Records) > 0 && ((maxRecords > 0 && len(page.Records) >= maxRecords) || (maxBytes > 0 && size+len(line) > maxBytes)) {
			page.More = true
			return false
		}
		page.Records = append(page.Records, r)
		page.Lines = append(page.Lines, bytes.Clone(line))
		size += len(line)
		page.NextSeq = pos + 1
		return true
	})
	if broke == nil && !page.More && fromSeq-1 <= through {
		switch {
		case end.pos < through:
			broke = fmt.Errorf("%w: transcript ends at seq %d, before the committed lastSeq %d", session.ErrIntegrity, end.pos, through)
		case through == committed && end.hash != lastHash:
			broke = fmt.Errorf("%w: the line at lastSeq %d does not carry the summary's lastHash", session.ErrIntegrity, through)
		}
	}
	if broke != nil && !errors.Is(broke, ErrStoreUnavailable) {
		j.markIntegrity(e, broke)
	} else if broke != nil {
		return Page{}, broke
	}
	e.sumMu.Lock()
	page.Integrity = e.view.Integrity
	e.sumMu.Unlock()
	return page, nil
}

// Summary returns a copy of the session's summary as served to readers.
func (j *Journal) Summary(sid string) (session.Summary, error) {
	e := j.lookup(sid)
	if e == nil {
		return session.Summary{}, ErrNotFound
	}
	e.sumMu.Lock()
	defer e.sumMu.Unlock()
	if !e.viewOK || e.deleted {
		return session.Summary{}, ErrNotFound
	}
	return cloneSummary(e.view), nil
}

func (j *Journal) lookup(sid string) *entry {
	j.mu.Lock()
	e := j.entries[sid]
	j.mu.Unlock()
	if e == nil {
		return nil
	}
	e.sumMu.Lock()
	defer e.sumMu.Unlock()
	if !e.viewOK || e.deleted || e.view.LastSeq == 0 {
		return nil
	}
	return e
}

func (j *Journal) markIntegrity(e *entry, cause error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.gone {
		return
	}
	j.markIntegrityLocked(e, cause)
}

func (j *Journal) markIntegrityLocked(e *entry, cause error) {
	if e.sum.Integrity == session.IntegrityFailed {
		return
	}
	e.sum.Integrity = session.IntegrityFailed
	j.cfg.Metrics.integrity()
	var ie *session.IntegrityError
	if errors.As(cause, &ie) {
		j.log.Error("journal: integrity failure", "session", e.id, "kind", ie.Kind.String(), "seq", ie.Seq)
	} else {
		j.log.Error("journal: integrity failure", "session", e.id)
	}
	e.publishLocked(j, true)
}

// catchUp folds the transcript lines past the summary into it (§13 step 4).
// It reads from lastSeq-1 so the summary's last line anchors the chain. A
// transcript that does not verify, or that the store reports corrupt, marks
// the session IntegrityFailed and refuses further writes to it.
func (j *Journal) catchUp(ctx context.Context, e *entry) error {
	last := e.sum.LastSeq
	var from uint64
	if last >= 1 {
		from = last - 1
	}
	trial := cloneSummary(e.sum)
	tail := e.tail
	var broke error
	seen, extra := 0, 0
	err := j.timed("read", func() error {
		it, err := j.store.Read(ctx, sessionstore.SessionID(e.id), from)
		if err != nil {
			return err
		}
		defer it.Close()
		var v *session.Verifier
		for it.Next() {
			line := it.Line()
			if v == nil {
				if last >= 1 {
					v = session.NewVerifier(e.id, last-1, peekPrev(line))
				} else {
					v = session.NewVerifier(e.id, 0, "")
				}
			}
			rec, verr := v.Next(line)
			if verr != nil {
				broke = verr
				return nil
			}
			seen++
			if last >= 1 && seen == 1 {
				if rec.Hash != e.sum.LastHash {
					broke = fmt.Errorf("%w: summary lastHash does not match the transcript", session.ErrIntegrity)
					return nil
				}
				continue
			}
			if aerr := trial.Apply(rec, len(line)); aerr != nil {
				broke = aerr
				return nil
			}
			t, terr := rec.Tail()
			if terr != nil {
				broke = terr
				return nil
			}
			tail = t
			extra++
		}
		return it.Err()
	})
	switch {
	case errors.Is(err, sessionstore.ErrCorrupt):
		broke = fmt.Errorf("%w: %w", session.ErrIntegrity, err)
	case err != nil:
		return fmt.Errorf("%w: catch up: %w", ErrStoreUnavailable, err)
	}
	if broke == nil && last >= 1 && seen == 0 {
		broke = fmt.Errorf("%w: transcript is shorter than the summary", session.ErrIntegrity)
	}
	e.caughtUp = true
	if broke != nil {
		e.stuck = true
		j.markIntegrityLocked(e, broke)
		return nil
	}
	if extra > 0 {
		e.sum, e.tail = trial, tail
		e.publishLocked(j, true)
	}
	return nil
}
