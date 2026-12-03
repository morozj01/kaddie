// Package sessionstore is the driver contract of harness spec 6.2: the
// interface kaddie-sessions holds, and every storage driver implements, for
// session transcripts and summaries. Lines and summaries are opaque bytes.
// Drivers are gRPC sidecars; package grpcstore carries this interface across
// the socket and package conformance is the suite every driver must pass.
package sessionstore

import (
	"context"
	"errors"
)

// SessionID is an opaque key. Drivers never derive anything from its content.
type SessionID string

// Store holds, per session, an append-only list of lines and one summary. A
// line's seq is its 1-based position in the list, so drivers count lines and
// never parse them.
type Store interface {
	// Append stores all of lines after the lines already stored, or none of
	// them, and returns only once they are durable. expectedSeq is the number
	// of lines already stored (0 for a new session); any other value is
	// ErrConflict. A line over MaxLineBytes is ErrLineTooLarge, and a session
	// that would exceed MaxSessionBytes is ErrSessionTooLarge.
	Append(ctx context.Context, id SessionID, expectedSeq uint64, lines [][]byte) error
	// Read returns the lines with seq > fromSeq, in order. An unknown session
	// reads as empty. A transcript the driver cannot read back as written is
	// ErrCorrupt, at open or from the iterator's Err.
	Read(ctx context.Context, id SessionID, fromSeq uint64) (LineIterator, error)
	PutSummary(ctx context.Context, id SessionID, summary []byte) error
	// GetSummary returns ErrNotFound for an unknown id.
	GetSummary(ctx context.Context, id SessionID) ([]byte, error)
	// ListSummaries returns every summary, ids with a reserved prefix
	// included, in a stable order.
	ListSummaries(ctx context.Context, page PageRequest) (SummaryPage, error)
	// Delete removes the transcript and the summary. An unknown id succeeds.
	Delete(ctx context.Context, id SessionID) error
	Capabilities() Capabilities
}

// LineIterator walks lines in seq order. The slice Line returns is valid until
// the next call to Next.
type LineIterator interface {
	Next() bool
	Line() []byte
	// Err reports why Next returned false, nil at the end of the lines.
	Err() error
	Close() error
}

// PageRequest asks for one page of summaries. The zero Token starts at the
// beginning, and a Limit of 0 lets the driver choose.
type PageRequest struct {
	Token string
	Limit int
}

// SummaryPage is one page of summaries. An empty NextToken ends the listing.
type SummaryPage struct {
	Items     []SummaryItem
	NextToken string
}

type SummaryItem struct {
	ID      SessionID
	Summary []byte
}

// Capabilities describes what a driver bounds and offers beyond the contract.
type Capabilities struct {
	MaxLineBytes    int64
	MaxSessionBytes int64
	Search          bool
	NativeRetention bool
	Immutable       bool
	Export          bool
}

var (
	ErrConflict        = errors.New("sessionstore: expected seq does not match the stored line count")
	ErrLineTooLarge    = errors.New("sessionstore: line exceeds the driver's maximum line size")
	ErrSessionTooLarge = errors.New("sessionstore: session would exceed the driver's maximum session size")
	ErrNotFound        = errors.New("sessionstore: not found")
	ErrImmutable       = errors.New("sessionstore: session is immutable")
	// ErrCorrupt is one session's stored transcript failing the driver's own
	// checks. It concerns that session only; the store is still available.
	ErrCorrupt = errors.New("sessionstore: stored transcript is corrupt")
)
