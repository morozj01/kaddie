package llm

import (
	"context"
	"errors"
)

// Provider is an adapter for one model API. Adapters stream every call, send
// no sampling parameters and bound each call by their configured timeout
// (harness §4.8.1).
type Provider interface {
	// Name is the adapter name, recorded as the llm_turn model's provider.
	Name() string
	// Model is the provider model ID every call uses.
	Model() string
	Caps() Caps
	Complete(ctx context.Context, req Request) (Response, error)
}

// ErrOpaqueCompaction refuses provider compaction the harness can't record
// (harness §4.6.6, HT30).
var ErrOpaqueCompaction = errors.New("opaque provider compaction refused")

// Complete is the one way the agent calls a model. It refuses to let a
// provider compact unless that provider reports what it compacted, and
// rejects a response that compacted without saying what it kept.
func Complete(ctx context.Context, p Provider, req Request) (Response, error) {
	transparent := p.Caps().Compaction == CompactionTransparent
	if req.AllowCompaction && !transparent {
		return Response{}, ErrOpaqueCompaction
	}
	resp, err := p.Complete(ctx, req)
	if err != nil {
		return Response{}, err
	}
	if c := resp.Compaction; c != nil && (!req.AllowCompaction || (c.Summary == "" && len(c.ClearedToolUseIDs) == 0)) {
		return Response{}, ErrOpaqueCompaction
	}
	return resp, nil
}
