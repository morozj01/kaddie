package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Script is what the mock serves: one Step per call to the Messages API, in
// order, whichever conversation the call belongs to. A test pushes a script
// for each scenario (PUT /admin/script), which also clears the recorded
// requests, so the cursor is the scenario's own.
type Script struct {
	Steps []Step `json:"steps"`
}

// Step is one assistant message: optional text, then tool_use blocks.
type Step struct {
	Text     string    `json:"text,omitempty"`
	ToolUses []ToolUse `json:"toolUses,omitempty"`
	Usage    Usage     `json:"usage"`
}

// ToolUse is one tool_use block. Input is the arguments object, as written.
type ToolUse struct {
	// ID defaults to toolu_<step>_<index>.
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// Usage is what the reply reports; a zero field takes a fixed default so a
// run's token budget moves.
type Usage struct {
	InputTokens  int `json:"inputTokens,omitempty"`
	OutputTokens int `json:"outputTokens,omitempty"`
}

const (
	defaultInputTokens  = 1000
	defaultOutputTokens = 100
	// chunkRunes splits text and tool arguments over several SSE deltas, so
	// the client's accumulation is exercised.
	chunkRunes = 24
)

func (s Script) validate() error {
	for i, st := range s.Steps {
		if st.Text == "" && len(st.ToolUses) == 0 {
			return fmt.Errorf("step %d has no text and no toolUses", i)
		}
		for j, tu := range st.ToolUses {
			if tu.Name == "" {
				return fmt.Errorf("step %d toolUses[%d]: name is empty", i, j)
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(tu.Input, &obj); err != nil || obj == nil {
				return fmt.Errorf("step %d toolUses[%d] (%s): input must be a JSON object", i, j, tu.Name)
			}
		}
	}
	return nil
}

// Recorded is one request the mock received.
type Recorded struct {
	N             int             `json:"n"`
	ReceivedAt    time.Time       `json:"receivedAt"`
	Path          string          `json:"path"`
	HasCredential bool            `json:"hasCredential"`
	Body          json.RawMessage `json:"body"`
}

// Mock serves the Anthropic Messages API (streaming) from a Script and
// records every request.
type Mock struct {
	mu     sync.Mutex
	script Script
	next   int
	reqs   []Recorded
}

func NewMock(s Script) *Mock { return &Mock{script: s} }

// SetScript replaces the script, rewinds the cursor and forgets the requests.
func (m *Mock) SetScript(s Script) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.script, m.next, m.reqs = s, 0, nil
}

// Handler is the API listener: POST /v1/messages.
func (m *Mock) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/messages", m.messages)
	return mux
}

type state struct {
	Served    int        `json:"served"`
	Remaining int        `json:"remaining"`
	Requests  []Recorded `json:"requests"`
}

// AdminHandler is the plain-HTTP listener the test drives:
//
//	GET  /healthz        200
//	GET  /admin/requests every recorded request, and the script's cursor
//	PUT  /admin/script   replace the script (JSON Script), reset cursor and requests
//	POST /admin/reset    rewind the cursor and forget the requests
func (m *Mock) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /admin/requests", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		st := state{Served: m.next, Remaining: len(m.script.Steps) - m.next, Requests: append([]Recorded{}, m.reqs...)}
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st)
	})
	mux.HandleFunc("PUT /admin/script", func(w http.ResponseWriter, r *http.Request) {
		var s Script
		dec := json.NewDecoder(io.LimitReader(r.Body, 8<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&s); err != nil {
			http.Error(w, "script: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.validate(); err != nil {
			http.Error(w, "script: "+err.Error(), http.StatusBadRequest)
			return
		}
		m.SetScript(s)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /admin/reset", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		m.next, m.reqs = 0, nil
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func (m *Mock) messages(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "reading the body: "+err.Error())
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the body is not JSON: "+err.Error())
		return
	}

	m.mu.Lock()
	rec := Recorded{N: len(m.reqs), ReceivedAt: time.Now().UTC(), Path: r.URL.Path, HasCredential: strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "), Body: json.RawMessage(body)}
	m.reqs = append(m.reqs, rec)
	idx := m.next
	var step Step
	exhausted := idx >= len(m.script.Steps)
	if !exhausted {
		step = m.script.Steps[idx]
		m.next++
	}
	m.mu.Unlock()

	if exhausted {
		apiError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("mockllm: the script is exhausted (call %d, %d steps)", idx+1, idx))
		return
	}
	writeStream(w, req.Model, idx, step)
}

func apiError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": msg}})
}

// writeStream answers in the Messages streaming (SSE) format.
func writeStream(w http.ResponseWriter, model string, idx int, st Step) {
	in, out := st.Usage.InputTokens, st.Usage.OutputTokens
	if in == 0 {
		in = defaultInputTokens
	}
	if out == 0 {
		out = defaultOutputTokens
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	send := func(ev any) {
		b, _ := json.Marshal(ev)
		var typ struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(b, &typ)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ.Type, b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	type obj = map[string]any

	send(obj{"type": "message_start", "message": obj{
		"id": fmt.Sprintf("msg_mock_%d", idx), "type": "message", "role": "assistant", "model": model,
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": obj{"input_tokens": in, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 1},
	}})
	block := 0
	if st.Text != "" {
		send(obj{"type": "content_block_start", "index": block, "content_block": obj{"type": "text", "text": ""}})
		for _, c := range chunks(st.Text) {
			send(obj{"type": "content_block_delta", "index": block, "delta": obj{"type": "text_delta", "text": c}})
		}
		send(obj{"type": "content_block_stop", "index": block})
		block++
	}
	for j, tu := range st.ToolUses {
		id := tu.ID
		if id == "" {
			id = fmt.Sprintf("toolu_%d_%d", idx, j)
		}
		var compact bytes.Buffer
		_ = json.Compact(&compact, tu.Input)
		send(obj{"type": "content_block_start", "index": block, "content_block": obj{"type": "tool_use", "id": id, "name": tu.Name, "input": obj{}}})
		for _, c := range chunks(compact.String()) {
			send(obj{"type": "content_block_delta", "index": block, "delta": obj{"type": "input_json_delta", "partial_json": c}})
		}
		send(obj{"type": "content_block_stop", "index": block})
		block++
	}
	stop := "end_turn"
	if len(st.ToolUses) > 0 {
		stop = "tool_use"
	}
	send(obj{"type": "message_delta", "delta": obj{"stop_reason": stop, "stop_sequence": nil}, "usage": obj{"output_tokens": out}})
	send(obj{"type": "message_stop"})
}

// chunks splits s into pieces of chunkRunes runes, never inside a rune.
func chunks(s string) []string {
	var out []string
	for len(s) > 0 {
		n, size := 0, 0
		for size < len(s) && n < chunkRunes {
			_, w := utf8.DecodeRuneInString(s[size:])
			size += w
			n++
		}
		out = append(out, s[:size])
		s = s[size:]
	}
	return out
}

// parseScript reads a script file's bytes, strictly.
func parseScript(b []byte) (Script, error) {
	var s Script
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Script{}, fmt.Errorf("script: %w", err)
	}
	return s, s.validate()
}
