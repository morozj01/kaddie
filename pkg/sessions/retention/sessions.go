package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

// ReasonRetentionExpired is the reason logged with a session that retention
// deleted (Session Store §14.1).
const ReasonRetentionExpired = "RetentionExpired"

// SessionSource lists the sessions in the journal. Only real sessions appear:
// tri_ and usr_ documents are not in the journal, so the pass cannot touch
// them (usr_ is exempt, harness §6.7).
type SessionSource interface {
	Snapshot() []session.Summary
}

// Sessions is one retention pass over the sessions.
type Sessions struct {
	Source SessionSource
	// Delete removes one session as an operator's DeleteSession does (it
	// aborts a non-terminal run, frees its slot and ends follow streams with
	// Deleted), but only when cond holds for the session's summary at the
	// moment of the delete, and reports whether it deleted.
	// Scheduler.DeleteSessionIf.
	Delete func(ctx context.Context, id string, cond func(session.Summary) bool) (bool, error)
	// Days is retentionDays. Zero or less keeps sessions forever.
	Days int
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	Log *slog.Logger
}

// SessionResult counts what one session pass did.
type SessionResult struct {
	// Deleted is the sessions this pass removed.
	Deleted int
	// AlreadyGone is the sessions deleted by someone else between the
	// snapshot and the delete.
	AlreadyGone int
	// Immutable is the sessions the store refused to delete yet. They stay
	// and the next pass tries again.
	Immutable int
}

// Run deletes every session whose lastActivityAt plus Days has passed, judged
// again at the delete so that activity since the snapshot keeps it.
// ErrImmutable from the store is not an error: the session is tried again on
// the next pass. Other delete failures don't stop the pass; Run returns them
// joined.
//
// With a NativeRetention driver the pass is unchanged. The Store contract has
// no summary-only delete, so Store.Delete is the one removal and the driver
// owns what it does to the transcript.
func (s *Sessions) Run(ctx context.Context) (SessionResult, error) {
	var res SessionResult
	if s.Days <= 0 {
		return res, nil
	}
	if s.Source == nil || s.Delete == nil {
		return res, errors.New("session retention pass needs a source and a delete func")
	}
	nowFn := s.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	now := nowFn()
	keep := time.Duration(s.Days) * 24 * time.Hour
	expired := func(sum session.Summary) (bool, error) {
		last, err := time.Parse(time.RFC3339Nano, sum.LastActivityAt)
		if err != nil {
			return false, fmt.Errorf("session %s: lastActivityAt %q: %w", sum.ID, sum.LastActivityAt, err)
		}
		return !last.Add(keep).After(now), nil
	}
	stillExpired := func(sum session.Summary) bool {
		ok, _ := expired(sum)
		return ok
	}

	var errs []error
	for _, sum := range s.Source.Snapshot() {
		if err := ctx.Err(); err != nil {
			return res, errors.Join(append(errs, err)...)
		}
		ok, err := expired(sum)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok {
			continue
		}
		deleted, err := s.Delete(ctx, sum.ID, stillExpired)
		switch {
		case err == nil && !deleted:
			log.Debug("retention: session active since the snapshot, kept", "session", sum.ID)
		case err == nil:
			res.Deleted++
			log.Info("session.deleted", "audit", true, "event", "session.deleted",
				"session", sum.ID, "actor", "retention", "reason", ReasonRetentionExpired)
		case errors.Is(err, sessionstore.ErrImmutable):
			res.Immutable++
			log.Debug("retention: store refused to delete an immutable session, trying again next pass", "session", sum.ID)
		case errors.Is(err, journal.ErrNotFound):
			res.AlreadyGone++
		default:
			errs = append(errs, fmt.Errorf("deleting session %s: %w", sum.ID, err))
		}
	}
	return res, errors.Join(errs...)
}
