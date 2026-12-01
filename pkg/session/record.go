// Package session defines the session record, its hash chain and the summary
// derived from records (Session Store §6, harness §6.1).
package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
)

const SchemaVersion = 1

var (
	// ErrIntegrity wraps every chain break. Use errors.As with *IntegrityError for the kind.
	ErrIntegrity = errors.New("session integrity failure")
	// ErrInvalidRecord marks a draft or stored record that breaks the record rules.
	ErrInvalidRecord = errors.New("invalid record")
)

// Record is one stored line. Run is empty for session-level records and Prev is
// empty for seq 1.
type Record struct {
	V       int             `json:"v"`
	Seq     uint64          `json:"seq"`
	TS      string          `json:"ts"`
	Session string          `json:"session"`
	Run     string          `json:"run"`
	Actor   string          `json:"actor"`
	Type    string          `json:"type"`
	Hash    string          `json:"hash"`
	Prev    string          `json:"prev"`
	Data    json.RawMessage `json:"data"`
}

// Draft is what a caller supplies; sealing fills in the rest.
type Draft struct {
	Run, Actor, Type string
	Data             json.RawMessage
}

// BreakKind says which chain rule a stored line broke.
type BreakKind int

const (
	BreakMalformed BreakKind = iota + 1
	BreakVersion
	BreakSeqGap
	BreakSessionMismatch
	BreakBadHash
	BreakPrevMismatch
)

func (k BreakKind) String() string {
	switch k {
	case BreakMalformed:
		return "Malformed"
	case BreakVersion:
		return "Version"
	case BreakSeqGap:
		return "SeqGap"
	case BreakSessionMismatch:
		return "SessionMismatch"
	case BreakBadHash:
		return "BadHash"
	case BreakPrevMismatch:
		return "PrevMismatch"
	}
	return fmt.Sprintf("BreakKind(%d)", int(k))
}

// IntegrityError reports the first broken line. Seq is the seq the verifier
// expected at that line.
type IntegrityError struct {
	Kind   BreakKind
	Seq    uint64
	Detail string
}

func (e *IntegrityError) Error() string {
	return fmt.Sprintf("session integrity failure at seq %d: %s: %s", e.Seq, e.Kind, e.Detail)
}

func (e *IntegrityError) Unwrap() error { return ErrIntegrity }

func integrityErr(kind BreakKind, seq uint64, format string, args ...any) error {
	return &IntegrityError{Kind: kind, Seq: seq, Detail: fmt.Sprintf(format, args...)}
}

// Record types only kaddie-sessions writes.
const (
	TypeSessionStarted = "session_started"
	TypeMessage        = "message"
	TypeSignal         = "signal"
	TypeRunQueued      = "run_queued"
	TypeRunClaimed     = "run_claimed"
	TypeRunEnded       = "run_ended"
	TypeNote           = "note"

	TypeToolCall        = "tool_call"
	TypeProposalCreated = "proposal_created"
)

var reservedTypes = []string{
	TypeSessionStarted, TypeMessage, TypeSignal, TypeRunQueued, TypeRunClaimed, TypeRunEnded, TypeNote,
}

func IsReserved(typ string) bool { return slices.Contains(reservedTypes, typ) }

// ReservedTypes returns a copy of the record types agents may not append.
func ReservedTypes() []string { return slices.Clone(reservedTypes) }

var agentTypePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ValidateAgentDraft checks what kaddie-sessions requires of an agent record
// before it is sealed: a well-formed unreserved type, an object for data, and
// well-formed values in the fields the summary reads. The 512 KiB line limit
// is the caller's check, because it applies to the sealed line.
func ValidateAgentDraft(d Draft) error {
	if !agentTypePattern.MatchString(d.Type) {
		return fmt.Errorf("%w: type %q does not match %s", ErrInvalidRecord, d.Type, agentTypePattern)
	}
	if IsReserved(d.Type) {
		return fmt.Errorf("%w: type %q is reserved", ErrInvalidRecord, d.Type)
	}
	if _, err := canonicalObject(d.Data); err != nil {
		return err
	}
	_, err := ParseAgentFields(d.Type, d.Data)
	return err
}

// NewDraft builds a draft whose data is the canonical JSON of data, which must
// encode as a JSON object.
func NewDraft(run, actor, typ string, data any) (Draft, error) {
	b, err := marshalCanonical(data)
	if err != nil {
		return Draft{}, fmt.Errorf("%w: data: %w", ErrInvalidRecord, err)
	}
	canon, err := canonicalObject(b)
	if err != nil {
		return Draft{}, err
	}
	return Draft{Run: run, Actor: actor, Type: typ, Data: canon}, nil
}
