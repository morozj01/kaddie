// Package mock is a scripted llm.Provider for tests (plan T5.1). It replays
// canned responses in order and records every request it receives, so a test
// can assert exactly what the agent sent the model.
package mock

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/morozj01/kaddie/pkg/llm"
)

// ErrScriptExhausted is returned by a call made after the last step.
var ErrScriptExhausted = errors.New("mock llm: script exhausted")

// Step is one scripted call: it returns Err when set, else Response. A
// response is replayed verbatim, so it may hold what a misbehaving model
// would send: tool calls with invalid JSON arguments or names the catalog
// doesn't have.
type Step struct {
	Response llm.Response
	Err      error
}

// Provider replays its steps in order.
type Provider struct {
	model string
	caps  llm.Caps

	mu       sync.Mutex
	steps    []Step
	requests []llm.Request
}

var _ llm.Provider = (*Provider)(nil)

// New returns a provider whose Caps are CompactionNone.
func New(model string, steps ...Step) *Provider {
	return &Provider{model: model, steps: slices.Clone(steps)}
}

// WithCaps sets what the provider reports about itself.
func (p *Provider) WithCaps(c llm.Caps) *Provider {
	p.caps = c
	return p
}

func (p *Provider) Name() string   { return "mock" }
func (p *Provider) Model() string  { return p.model }
func (p *Provider) Caps() llm.Caps { return p.caps }

// Complete records req, then returns the next step. A call past the last step
// is recorded too and returns ErrScriptExhausted.
func (p *Provider) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.requests)
	p.requests = append(p.requests, cloneRequest(req))
	if n >= len(p.steps) {
		return llm.Response{}, ErrScriptExhausted
	}
	s := p.steps[n]
	if s.Err != nil {
		return llm.Response{}, s.Err
	}
	return cloneResponse(s.Response), nil
}

// Requests returns every request received, deep-copied, in order.
func (p *Provider) Requests() []llm.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]llm.Request, len(p.requests))
	for i, r := range p.requests {
		out[i] = cloneRequest(r)
	}
	return out
}

func cloneRequest(r llm.Request) llm.Request {
	r.System = slices.Clone(r.System)
	if r.Tools != nil {
		tools := make([]llm.ToolDef, len(r.Tools))
		for i, t := range r.Tools {
			t.InputSchema = cloneRaw(t.InputSchema)
			tools[i] = t
		}
		r.Tools = tools
	}
	if r.Messages != nil {
		msgs := make([]llm.Message, len(r.Messages))
		for i, m := range r.Messages {
			m.Blocks = cloneBlocks(m.Blocks)
			msgs[i] = m
		}
		r.Messages = msgs
	}
	return r
}

func cloneBlocks(bs []llm.Block) []llm.Block {
	if bs == nil {
		return nil
	}
	out := make([]llm.Block, len(bs))
	for i, b := range bs {
		if b.Text != nil {
			s := *b.Text
			b.Text = &s
		}
		if b.ToolUse != nil {
			u := cloneToolUse(*b.ToolUse)
			b.ToolUse = &u
		}
		if b.ToolResult != nil {
			r := *b.ToolResult
			b.ToolResult = &r
		}
		out[i] = b
	}
	return out
}

func cloneResponse(r llm.Response) llm.Response {
	if r.ToolCalls != nil {
		calls := make([]llm.ToolUse, len(r.ToolCalls))
		for i, c := range r.ToolCalls {
			calls[i] = cloneToolUse(c)
		}
		r.ToolCalls = calls
	}
	if r.Compaction != nil {
		c := *r.Compaction
		c.ClearedToolUseIDs = slices.Clone(c.ClearedToolUseIDs)
		r.Compaction = &c
	}
	return r
}

func cloneToolUse(u llm.ToolUse) llm.ToolUse {
	u.Arguments = cloneRaw(u.Arguments)
	return u
}

func cloneRaw(m json.RawMessage) json.RawMessage { return slices.Clone(m) }
