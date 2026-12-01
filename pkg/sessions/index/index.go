// Package index is the read view ListSessions walks (Session Store §8.5). It
// holds no state: the journal owns the summaries, and these functions order,
// filter and page a snapshot of them.
package index

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/morozj01/kaddie/pkg/session"
)

// ErrBudget is what an admit function returns to stop the walk because the
// request has spent its access reviews.
var ErrBudget = errors.New("index: review budget spent")

// Filter narrows a listing. Every field that is set must match; a zero field
// matches everything. Filters only narrow.
type Filter struct {
	Source          session.Source
	Trigger         string
	TriggerInstance string
	RequestedBy     string
	// Namespace matches a session whose Namespaces contain it.
	Namespace string
	// Object matches a session whose Objects contain it exactly.
	Object *session.ObjectRef
	// Proposal matches a session whose Proposals contain it.
	Proposal string
	// From and To bound CreatedAt, both inclusive.
	From, To time.Time
}

// Match reports whether s passes the filter. The reserved tri_ and usr_
// documents never match.
func (f Filter) Match(s session.Summary) bool {
	switch {
	case strings.HasPrefix(s.ID, "tri_") || strings.HasPrefix(s.ID, "usr_"):
		return false
	case f.Source != "" && s.Source != f.Source:
		return false
	case f.Trigger != "" && s.Trigger != f.Trigger:
		return false
	case f.TriggerInstance != "" && s.TriggerInstance != f.TriggerInstance:
		return false
	case f.RequestedBy != "" && s.RequestedBy != f.RequestedBy:
		return false
	case f.Namespace != "" && !slices.Contains(s.Namespaces, f.Namespace):
		return false
	case f.Object != nil && !slices.Contains(s.Objects, *f.Object):
		return false
	case f.Proposal != "" && !slices.Contains(s.Proposals, f.Proposal):
		return false
	}
	if !f.From.IsZero() || !f.To.IsZero() {
		created, err := time.Parse(time.RFC3339Nano, s.CreatedAt)
		if err != nil || (!f.From.IsZero() && created.Before(f.From)) || (!f.To.IsZero() && created.After(f.To)) {
			return false
		}
	}
	return true
}

// Order sorts summaries most recently active first, ties by id, in place.
func Order(sums []session.Summary) {
	slices.SortFunc(sums, func(a, b session.Summary) int {
		if c := strings.Compare(b.LastActivityAt, a.LastActivityAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// Cursor is a position in the order Order gives: the session last examined.
// Timestamps are fixed-width RFC 3339, so they compare as strings.
type Cursor struct {
	LastActivityAt string `json:"la"`
	ID             string `json:"id"`
}

// CursorOf is the position of s.
func CursorOf(s session.Summary) Cursor { return Cursor{LastActivityAt: s.LastActivityAt, ID: s.ID} }

// precedes reports whether s sorts at or before the cursor.
func (c Cursor) precedes(s session.Summary) bool {
	if cmp := strings.Compare(s.LastActivityAt, c.LastActivityAt); cmp != 0 {
		return cmp > 0
	}
	return s.ID <= c.ID
}

// Page walks the ordered summaries that follow after (all of them when nil),
// keeps those that match f, and admits each in turn until it holds size.
//
// admit decides whether the caller may see a summary. Returning ErrBudget
// stops the walk before that summary. Any other error aborts the walk.
//
// next is where the next call resumes, nil when no match is left. A session
// updated between calls moves ahead of the cursor, so it is never listed
// twice; sessions the cursor has not reached keep their place.
func Page(ordered []session.Summary, f Filter, after *Cursor, size int, admit func(session.Summary) (bool, error)) (items []session.Summary, next *Cursor, err error) {
	resume := after
	for _, s := range ordered {
		if after != nil && after.precedes(s) {
			continue
		}
		if !f.Match(s) {
			continue
		}
		if len(items) >= size {
			return items, resume, nil
		}
		ok, err := admit(s)
		switch {
		case errors.Is(err, ErrBudget):
			return items, resume, nil
		case err != nil:
			return nil, nil, err
		case ok:
			items = append(items, s)
		}
		c := CursorOf(s)
		resume = &c
	}
	return items, nil, nil
}
