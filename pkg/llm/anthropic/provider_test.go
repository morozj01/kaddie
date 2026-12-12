package anthropic_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/llm/anthropic"
)

// fakeAPI speaks the Messages streaming (SSE) format. It records each request
// and answers with the next scripted handler.
type fakeAPI struct {
	srv *httptest.Server

	mu      sync.Mutex
	reqs    []recorded
	handler []http.HandlerFunc
}

type recorded struct {
	Path   string
	Header http.Header
	Body   []byte
}

func (r recorded) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("request body is not JSON: %v\n%s", err, r.Body)
	}
	return m
}

func newFakeAPI(t *testing.T, handlers ...http.HandlerFunc) *fakeAPI {
	t.Helper()
	f := &fakeAPI{handler: handlers}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		n := len(f.reqs)
		f.reqs = append(f.reqs, recorded{Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
		f.mu.Unlock()
		if n >= len(f.handler) {
			http.Error(w, "unscripted call", http.StatusTeapot)
			return
		}
		f.handler[n](w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) requests() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recorded(nil), f.reqs...)
}

func sseBody(events ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			var typ struct{ Type string }
			_ = json.Unmarshal([]byte(e), &typ)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ.Type, e)
		}
	}
}

func msgStart(in, cacheRead, cacheCreate int) string {
	return fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":1}}}`, in, cacheCreate, cacheRead)
}

func textBlock(i int, parts ...string) []string {
	ev := []string{fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"text","text":""}}`, i)}
	for _, p := range parts {
		ev = append(ev, fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"text_delta","text":%q}}`, i, p))
	}
	return append(ev, fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
}

func toolBlock(i int, id, name string, jsonParts ...string) []string {
	ev := []string{fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"tool_use","id":%q,"name":%q,"input":{}}}`, i, id, name)}
	for _, p := range jsonParts {
		ev = append(ev, fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"input_json_delta","partial_json":%q}}`, i, p))
	}
	return append(ev, fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
}

func msgEnd(stop string, out int) []string {
	return []string{
		fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":%d}}`, stop, out),
		`{"type":"message_stop"}`,
	}
}

func stream(parts ...[]string) http.HandlerFunc {
	var all []string
	for _, p := range parts {
		all = append(all, p...)
	}
	return sseBody(all...)
}

func credentials(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "api-key")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func newProvider(t *testing.T, f *fakeAPI, mutate ...func(*anthropic.Config)) *anthropic.Provider {
	t.Helper()
	cfg := anthropic.Config{
		Provider:        "anthropic",
		Endpoint:        f.srv.URL,
		Model:           "claude-opus-5-5",
		CredentialsFile: credentials(t, "sk-test-key\n"),
		MaxOutputTokens: 32768,
		Timeout:         10 * time.Second,
	}
	for _, m := range mutate {
		m(&cfg)
	}
	p, err := anthropic.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func str(s string) *string { return &s }

func hello() http.HandlerFunc {
	return stream([]string{msgStart(5, 0, 0)}, textBlock(0, "ok"), msgEnd("end_turn", 1))
}

func TestRequest_ShapeSamplingCompactionAndAuth(t *testing.T) {
	f := newFakeAPI(t, hello())
	p := newProvider(t, f)

	schema := json.RawMessage(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"kind":{"type":"string"},"limit":{"type":"integer","maximum":100}},"required":["kind"],"additionalProperties":false}`)
	req := llm.Request{
		System: []llm.TextBlock{{Text: "1a"}, {Text: "1c"}, {Text: "1d", CacheBreak: true}},
		Tools: []llm.ToolDef{
			{Name: "list_resources", Description: "List things", InputSchema: schema},
			{Name: "update_case_file", Description: "Write the case file", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
		Messages: []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{{Text: str("investigate")}}}},
	}
	if _, err := llm.Complete(context.Background(), p, req); err != nil {
		t.Fatal(err)
	}

	got := f.requests()
	if len(got) != 1 {
		t.Fatalf("%d requests, want 1", len(got))
	}
	if got[0].Path != "/v1/messages" {
		t.Errorf("path = %s, want the non-beta /v1/messages", got[0].Path)
	}
	if a := got[0].Header.Get("Authorization"); a != "Bearer sk-test-key" {
		t.Errorf("authorization = %q, want the credentials file's key without its newline", a)
	}
	if v := got[0].Header.Get("Anthropic-Beta"); v != "" {
		t.Errorf("anthropic-beta = %q, want none: no beta feature is requested", v)
	}

	body := got[0].json(t)
	allowed := map[string]bool{"model": true, "max_tokens": true, "messages": true, "system": true, "tools": true, "stream": true}
	for k := range body {
		if !allowed[k] {
			t.Errorf("request body has field %q: only %v may be sent (no temperature, top_p, top_k, thinking, context_management, output_config)", k, allowed)
		}
	}
	if body["model"] != "claude-opus-5-5" || body["max_tokens"] != float64(32768) || body["stream"] != true {
		t.Errorf("model/max_tokens/stream = %v/%v/%v", body["model"], body["max_tokens"], body["stream"])
	}

	// One breakpoint on the last system block marked CacheBreak, one on the
	// last tool, nowhere else.
	system := body["system"].([]any)
	for i, b := range system {
		_, has := b.(map[string]any)["cache_control"]
		if has != (i == 2) {
			t.Errorf("system[%d] cache_control present = %v", i, has)
		}
	}
	if cc := system[2].(map[string]any)["cache_control"]; fmt.Sprint(cc) != "map[type:ephemeral]" {
		t.Errorf("system cache_control = %v, want ephemeral", cc)
	}
	tools := body["tools"].([]any)
	for i, tl := range tools {
		_, has := tl.(map[string]any)["cache_control"]
		if has != (i == 1) {
			t.Errorf("tools[%d] cache_control present = %v", i, has)
		}
	}
	if strings.Count(string(got[0].Body), "cache_control") != 2 {
		t.Errorf("want exactly 2 cache_control breakpoints: %s", got[0].Body)
	}

	// The schema reaches the API as written, extras included.
	tool0 := tools[0].(map[string]any)
	var wantSchema, gotSchema any
	_ = json.Unmarshal(schema, &wantSchema)
	gotSchema = tool0["input_schema"]
	if fmt.Sprint(gotSchema) != fmt.Sprint(wantSchema) {
		t.Errorf("input_schema = %v, want %v", gotSchema, wantSchema)
	}
	if tool0["name"] != "list_resources" || tool0["description"] != "List things" {
		t.Errorf("tool 0 = %v", tool0)
	}
	if tools[1].(map[string]any)["input_schema"].(map[string]any)["type"] != "object" {
		t.Errorf("tool 1 schema = %v", tools[1])
	}
}

func TestRequest_NoBreakpointsWithoutToolsOrCacheBreak(t *testing.T) {
	f := newFakeAPI(t, hello())
	p := newProvider(t, f)
	_, err := p.Complete(context.Background(), llm.Request{
		System:          []llm.TextBlock{{Text: "only"}},
		Messages:        []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{{Text: str("x")}}}},
		MaxOutputTokens: 123,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := f.requests()[0]
	if strings.Contains(string(r.Body), "cache_control") || strings.Contains(string(r.Body), `"tools"`) {
		t.Errorf("unexpected cache_control or tools: %s", r.Body)
	}
	if r.json(t)["max_tokens"] != float64(123) {
		t.Errorf("max_tokens = %v, want the request's 123 over the config's default", r.json(t)["max_tokens"])
	}
}

func TestRequest_LastCacheBreakWins(t *testing.T) {
	f := newFakeAPI(t, hello())
	p := newProvider(t, f)
	_, err := p.Complete(context.Background(), llm.Request{
		System:   []llm.TextBlock{{Text: "a", CacheBreak: true}, {Text: "b", CacheBreak: true}, {Text: "c"}},
		Messages: []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{{Text: str("x")}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	system := f.requests()[0].json(t)["system"].([]any)
	for i, b := range system {
		if _, has := b.(map[string]any)["cache_control"]; has != (i == 1) {
			t.Errorf("system[%d] cache_control present = %v, want only the last marked block", i, has)
		}
	}
}

func TestToolRoundTrip(t *testing.T) {
	f := newFakeAPI(t,
		stream(
			[]string{msgStart(100, 0, 0)},
			textBlock(0, "Let me ", "look."),
			toolBlock(1, "toolu_a", "get_resource", `{"kind":`, `"Pod","name":"web"}`),
			toolBlock(2, "toolu_b", "list_resources", `{"kind":"Node"}`),
			msgEnd("tool_use", 40)),
		hello(),
	)
	p := newProvider(t, f)

	req := llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{{Text: str("why is web down?")}}}}}
	resp, err := p.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "Let me look." || resp.StopReason != "tool_use" || len(resp.ToolCalls) != 2 {
		t.Fatalf("response = %+v", resp)
	}
	a, b := resp.ToolCalls[0], resp.ToolCalls[1]
	if a.ID != "toolu_a" || a.Name != "get_resource" || string(a.Arguments) != `{"kind":"Pod","name":"web"}` {
		t.Errorf("call 0 = %+v (%s)", a, a.Arguments)
	}
	if b.ID != "toolu_b" || string(b.Arguments) != `{"kind":"Node"}` {
		t.Errorf("call 1 = %+v (%s)", b, b.Arguments)
	}
	if resp.Compaction != nil {
		t.Errorf("compaction = %+v, want none", resp.Compaction)
	}

	// Send the calls back with their results, one an error.
	req.Messages = append(req.Messages,
		llm.Message{Role: llm.RoleAssistant, Blocks: []llm.Block{
			{Text: str(resp.Text)},
			{ToolUse: &a}, {ToolUse: &b},
		}},
		llm.Message{Role: llm.RoleUser, Blocks: []llm.Block{
			{ToolResult: &llm.ToolResult{ToolUseID: "toolu_a", Content: "pod web: CrashLoopBackOff"}},
			{ToolResult: &llm.ToolResult{ToolUseID: "toolu_b", Content: "forbidden", IsError: true}},
			{ToolResult: &llm.ToolResult{ToolUseID: "toolu_c"}},
		}},
	)
	if _, err := p.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}

	msgs := f.requests()[1].json(t)["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("%d messages sent, want 3", len(msgs))
	}
	asst := msgs[1].(map[string]any)
	if asst["role"] != "assistant" {
		t.Errorf("message 1 role = %v", asst["role"])
	}
	ac := asst["content"].([]any)
	if len(ac) != 3 {
		t.Fatalf("assistant content = %v", ac)
	}
	tu := ac[1].(map[string]any)
	if tu["type"] != "tool_use" || tu["id"] != "toolu_a" || tu["name"] != "get_resource" ||
		fmt.Sprint(tu["input"]) != "map[kind:Pod name:web]" {
		t.Errorf("replayed tool_use = %v", tu)
	}
	uc := msgs[2].(map[string]any)["content"].([]any)
	r0, r1, r2 := uc[0].(map[string]any), uc[1].(map[string]any), uc[2].(map[string]any)
	if r0["type"] != "tool_result" || r0["tool_use_id"] != "toolu_a" || r0["is_error"] != nil ||
		fmt.Sprint(r0["content"]) != "[map[text:pod web: CrashLoopBackOff type:text]]" {
		t.Errorf("result 0 = %v", r0)
	}
	if r1["tool_use_id"] != "toolu_b" || r1["is_error"] != true {
		t.Errorf("result 1 = %v", r1)
	}
	if _, has := r2["content"]; has {
		t.Errorf("an empty result must send no empty text block: %v", r2)
	}
}

func TestUsage_CountsCacheTokensAsInput(t *testing.T) {
	f := newFakeAPI(t, stream(
		[]string{msgStart(7, 1000, 200)}, textBlock(0, "x"), msgEnd("end_turn", 33)))
	resp, err := newProvider(t, f).Complete(context.Background(), llm.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if want := (llm.Usage{InputTokens: 7 + 1000 + 200, OutputTokens: 33}); resp.Usage != want {
		t.Errorf("usage = %+v, want %+v", resp.Usage, want)
	}
}

func TestResponse_CutOffToolCallStaysMalformed(t *testing.T) {
	f := newFakeAPI(t, stream(
		[]string{msgStart(1, 0, 0)},
		toolBlock(0, "toolu_x", "get_resource", `{"kind":"Po`),
		msgEnd("max_tokens", 9)))
	resp, err := newProvider(t, f).Complete(context.Background(), llm.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StopReason != "max_tokens" || len(resp.ToolCalls) != 1 {
		t.Fatalf("response = %+v", resp)
	}
	if got := string(resp.ToolCalls[0].Arguments); got != `{"kind":"Po` {
		t.Errorf("arguments = %q, want the cut-off text, not an empty object", got)
	}
}

func TestResponse_ToolCallWithoutArguments(t *testing.T) {
	f := newFakeAPI(t, stream([]string{msgStart(1, 0, 0)}, toolBlock(0, "toolu_x", "get_protections"), msgEnd("tool_use", 2)))
	resp, err := newProvider(t, f).Complete(context.Background(), llm.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(resp.ToolCalls[0].Arguments); got != `{}` {
		t.Errorf("arguments = %q, want {}", got)
	}
}

func TestRequest_MalformedEarlierCallIsReplayedEmpty(t *testing.T) {
	f := newFakeAPI(t, hello())
	for _, args := range []json.RawMessage{json.RawMessage(`{"kind":`), nil, json.RawMessage(`[1]`), json.RawMessage(`null`)} {
		f.handler = append(f.handler, hello())
		_ = args
	}
	p := newProvider(t, f)
	for i, args := range []json.RawMessage{json.RawMessage(`{"kind":`), nil, json.RawMessage(`[1]`), json.RawMessage(`null`)} {
		_, err := p.Complete(context.Background(), llm.Request{Messages: []llm.Message{
			{Role: llm.RoleUser, Blocks: []llm.Block{{Text: str("go")}}},
			{Role: llm.RoleAssistant, Blocks: []llm.Block{{ToolUse: &llm.ToolUse{ID: "t", Name: "n", Arguments: args}}}},
			{Role: llm.RoleUser, Blocks: []llm.Block{{ToolResult: &llm.ToolResult{ToolUseID: "t", Content: "invalid arguments", IsError: true}}}},
		}})
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		msgs := f.requests()[i].json(t)["messages"].([]any)
		input := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)["input"]
		if fmt.Sprint(input) != "map[]" {
			t.Errorf("case %d: replayed input = %v, want {}", i, input)
		}
	}
}

func TestRequest_InvalidRequestsFailBeforeTheNetwork(t *testing.T) {
	tests := map[string]llm.Request{
		"block with two fields":  {Messages: []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{{Text: str("a"), ToolResult: &llm.ToolResult{}}}}}},
		"empty block":            {Messages: []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{{}}}}},
		"unknown role":           {Messages: []llm.Message{{Role: "system", Blocks: []llm.Block{{Text: str("a")}}}}},
		"schema not an object":   {Tools: []llm.ToolDef{{Name: "t", InputSchema: json.RawMessage(`[]`)}}},
		"schema of another type": {Tools: []llm.ToolDef{{Name: "t", InputSchema: json.RawMessage(`{"type":"string"}`)}}},
		"compaction":             {AllowCompaction: true},
	}
	for name, req := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			_, err := newProvider(t, f).Complete(context.Background(), req)
			if err == nil || llm.IsRetryable(err) {
				t.Fatalf("err = %v, want a non-retryable error", err)
			}
			if n := len(f.requests()); n != 0 {
				t.Errorf("%d requests reached the server", n)
			}
		})
	}
}

func TestHT30_AdapterNeverCompactsAndIsRefusedIfAskedTo(t *testing.T) {
	f := newFakeAPI(t)
	p := newProvider(t, f)
	if got := p.Caps().Compaction; got != llm.CompactionNone {
		t.Fatalf("caps = %v, want CompactionNone", got)
	}
	_, err := llm.Complete(context.Background(), p, llm.Request{AllowCompaction: true})
	if !errors.Is(err, llm.ErrOpaqueCompaction) {
		t.Fatalf("err = %v, want ErrOpaqueCompaction", err)
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests reached the server", n)
	}
}

func TestComplete_HonoursTimeout(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: message_start\ndata: %s\n\n", msgStart(1, 0, 0))
		w.(http.Flusher).Flush()
		select { // a stream that stalls after its first event
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	p := newProvider(t, f, func(c *anthropic.Config) { c.Timeout = 200 * time.Millisecond })

	start := time.Now()
	_, err := p.Complete(context.Background(), llm.Request{})
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("call took %s, want about the 200ms timeout", d)
	}
	var le *llm.Error
	if !errors.As(err, &le) || !le.Retryable || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a retryable llm.Error wrapping DeadlineExceeded", err)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests, want 1: the timeout bounds retries too", n)
	}
}

func TestComplete_CallerCancelIsNotAProviderError(t *testing.T) {
	started := make(chan struct{})
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})
	p := newProvider(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()

	_, err := p.Complete(ctx, llm.Request{})
	var le *llm.Error
	if !errors.Is(err, context.Canceled) || errors.As(err, &le) {
		t.Fatalf("err = %v, want the bare context.Canceled", err)
	}
}

func apiError(status int, typ string, header ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"type":"error","error":{"type":%q,"message":"boom %s"},"request_id":"req_1"}`, typ, typ)
	}
}

func TestErrors_RetryableOrNot(t *testing.T) {
	stop := []string{"X-Should-Retry", "false"} // keep the SDK's own retries out of the classification test
	tests := []struct {
		name      string
		handler   http.HandlerFunc
		retryable bool
		status    int
	}{
		{"bad request", apiError(400, "invalid_request_error", stop...), false, 400},
		{"unauthorized", apiError(401, "authentication_error", stop...), false, 401},
		{"forbidden", apiError(403, "permission_error", stop...), false, 403},
		{"not found", apiError(404, "not_found_error", stop...), false, 404},
		{"too large", apiError(413, "request_too_large", stop...), false, 413},
		{"rate limited", apiError(429, "rate_limit_error", stop...), true, 429},
		{"server error", apiError(500, "api_error", stop...), true, 500},
		{"overloaded", apiError(529, "overloaded_error", stop...), true, 529},
		{"overloaded in an open stream", sseBody(msgStart(1, 0, 0), `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`), true, 200},
		{"invalid request in an open stream", sseBody(msgStart(1, 0, 0), `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`), false, 200},
		{"stream cut before message_stop", stream([]string{msgStart(1, 0, 0)}, textBlock(0, "par")), true, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeAPI(t, tc.handler)
			_, err := newProvider(t, f).Complete(context.Background(), llm.Request{})
			var le *llm.Error
			if !errors.As(err, &le) {
				t.Fatalf("err = %v, want an *llm.Error", err)
			}
			if le.Retryable != tc.retryable || llm.IsRetryable(err) != tc.retryable || le.Status != tc.status {
				t.Errorf("retryable=%v status=%d, want retryable=%v status=%d (%v)", le.Retryable, le.Status, tc.retryable, tc.status, err)
			}
			if !strings.HasPrefix(le.Message, "anthropic: ") {
				t.Errorf("message = %q", le.Message)
			}
			if strings.Contains(le.Message, "sk-test-key") {
				t.Errorf("message leaks the key: %q", le.Message)
			}
		})
	}
}

func TestErrors_SDKRetriesTransientFailuresBeforeStreaming(t *testing.T) {
	f := newFakeAPI(t, apiError(529, "overloaded_error", "Retry-After-Ms", "1"), hello())
	resp, err := newProvider(t, f).Complete(context.Background(), llm.Request{})
	if err != nil || resp.Text != "ok" {
		t.Fatalf("resp = %+v, err = %v, want success after the SDK's retry", resp, err)
	}
	if n := len(f.requests()); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

func TestNew_ValidatesConfig(t *testing.T) {
	good := anthropic.Config{
		Endpoint: "https://llm.example.com", Model: "m", CredentialsFile: credentials(t, "k"),
		MaxOutputTokens: 10, Timeout: time.Second,
	}
	tests := []struct {
		name   string
		mutate func(*anthropic.Config)
		want   string
	}{
		{"wrong provider", func(c *anthropic.Config) { c.Provider = "openai" }, "provider"},
		{"no endpoint", func(c *anthropic.Config) { c.Endpoint = "" }, "endpoint"},
		{"endpoint without scheme", func(c *anthropic.Config) { c.Endpoint = "llm.example.com" }, "endpoint"},
		{"no model", func(c *anthropic.Config) { c.Model = "" }, "model"},
		{"no max tokens", func(c *anthropic.Config) { c.MaxOutputTokens = 0 }, "maxOutputTokens"},
		{"no timeout", func(c *anthropic.Config) { c.Timeout = 0 }, "timeout"},
		{"missing credentials file", func(c *anthropic.Config) { c.CredentialsFile = filepath.Join(t.TempDir(), "nope") }, "credentials"},
		{"empty credentials file", func(c *anthropic.Config) { c.CredentialsFile = credentials(t, " \n") }, "empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := good
			tc.mutate(&cfg)
			if _, err := anthropic.New(cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
	p, err := anthropic.New(good)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name() != "anthropic" || p.Model() != "m" {
		t.Errorf("name/model = %s/%s", p.Name(), p.Model())
	}
}

func TestEndpointAndCredentialOnlyFromConfig(t *testing.T) {
	trap := newFakeAPI(t, hello())
	t.Setenv("ANTHROPIC_BASE_URL", trap.srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-token")
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Leak: yes")

	f := newFakeAPI(t, hello())
	if _, err := newProvider(t, f).Complete(context.Background(), llm.Request{}); err != nil {
		t.Fatal(err)
	}
	if n := len(trap.requests()); n != 0 {
		t.Fatalf("%d requests went to the endpoint from the environment", n)
	}
	h := f.requests()[0].Header
	if h.Get("Authorization") != "Bearer sk-test-key" || h.Get("X-Api-Key") != "" || h.Get("X-Leak") != "" {
		t.Errorf("headers carry environment values: %v", h)
	}
}

// The cached prefix matches only byte for byte (harness §4.8.2), so the same
// request must serialise identically every time, whatever the map order.
func TestRequest_ByteStableForPromptCaching(t *testing.T) {
	const calls = 25
	handlers := make([]http.HandlerFunc, calls)
	for i := range handlers {
		handlers[i] = hello()
	}
	f := newFakeAPI(t, handlers...)
	p := newProvider(t, f)
	req := llm.Request{
		System: []llm.TextBlock{{Text: "s", CacheBreak: true}},
		Tools: []llm.ToolDef{{Name: "t", InputSchema: json.RawMessage(
			`{"type":"object","properties":{"a":{"type":"string"}},"$defs":{"x":{}},"additionalProperties":false,"title":"T","description":"d","minProperties":0,"maxProperties":9,"patternProperties":{},"examples":[1]}`)}},
		Messages: []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{{Text: str("x")}}}},
	}
	for range calls {
		if _, err := p.Complete(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	reqs := f.requests()
	for i, r := range reqs[1:] {
		if string(r.Body) != string(reqs[0].Body) {
			t.Fatalf("request %d differs from request 0:\n%s\n%s", i+1, r.Body, reqs[0].Body)
		}
	}
}

func TestRequest_SchemaWithoutTypeOrAtAll(t *testing.T) {
	f := newFakeAPI(t, hello())
	_, err := newProvider(t, f).Complete(context.Background(), llm.Request{Tools: []llm.ToolDef{
		{Name: "untyped", InputSchema: json.RawMessage(`{"properties":{"a":{"type":"string"}}}`)},
		{Name: "none"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	tools := f.requests()[0].json(t)["tools"].([]any)
	if got := fmt.Sprint(tools[0].(map[string]any)["input_schema"]); got != "map[properties:map[a:map[type:string]] type:object]" {
		t.Errorf("untyped schema sent as %s", got)
	}
	if got := fmt.Sprint(tools[1].(map[string]any)["input_schema"]); got != "map[properties:map[] type:object]" {
		t.Errorf("missing schema sent as %s", got)
	}
}

// The API key travels with every call, so the endpoint is https; plain http is
// for a loopback host only, as for the tools client.
func TestNew_EndpointIsHTTPSOrPlainHTTPToLoopback(t *testing.T) {
	cfg := func(endpoint string) anthropic.Config {
		return anthropic.Config{Endpoint: endpoint, Model: "m", CredentialsFile: credentials(t, "k"), MaxOutputTokens: 10, Timeout: time.Second}
	}
	for _, endpoint := range []string{
		"https://llm.example.com", "https://llm.example.com:8443/v1",
		"http://localhost:8080", "http://127.0.0.1:9", "http://[::1]:9/v1", "http://127.0.0.2",
	} {
		if _, err := anthropic.New(cfg(endpoint)); err != nil {
			t.Errorf("endpoint %q: %v", endpoint, err)
		}
	}
	for _, endpoint := range []string{
		"http://llm.example.com", "http://llm.example.com:8080/v1", "http://10.0.0.5", "http://localhost.example.com",
		"http://127.0.0.1@llm.example.com", "http://llm.example.com/127.0.0.1",
	} {
		if _, err := anthropic.New(cfg(endpoint)); err == nil || !strings.Contains(err.Error(), "https") {
			t.Errorf("endpoint %q: err = %v, want it refused as not https", endpoint, err)
		}
	}
}
