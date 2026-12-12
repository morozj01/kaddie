package llm_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/llm/mock"
)

func compacted(c *llm.Compaction) mock.Step {
	return mock.Step{Response: llm.Response{Text: "ok", Compaction: c}}
}

func TestHT30_CompleteRefusesOpaqueCompaction(t *testing.T) {
	tests := []struct {
		name    string
		mode    llm.CompactionMode
		allow   bool
		step    mock.Step
		wantErr error
		calls   int
	}{
		{
			name: "opaque provider is refused before any call", mode: llm.CompactionOpaque, allow: true,
			step: compacted(&llm.Compaction{Summary: "s"}), wantErr: llm.ErrOpaqueCompaction, calls: 0,
		},
		{
			name: "provider that never compacts is refused before any call", mode: llm.CompactionNone, allow: true,
			step: compacted(nil), wantErr: llm.ErrOpaqueCompaction, calls: 0,
		},
		{
			name: "compaction nobody allowed is refused", mode: llm.CompactionNone, allow: false,
			step: compacted(&llm.Compaction{Summary: "s"}), wantErr: llm.ErrOpaqueCompaction, calls: 1,
		},
		{
			name: "opaque provider is fine while compaction is off", mode: llm.CompactionOpaque, allow: false,
			step: compacted(nil), calls: 1,
		},
		{
			name: "compaction with neither summary nor cleared IDs is refused", mode: llm.CompactionTransparent, allow: true,
			step: compacted(&llm.Compaction{}), wantErr: llm.ErrOpaqueCompaction, calls: 1,
		},
		{
			name: "empty summary and empty cleared list is refused", mode: llm.CompactionTransparent, allow: true,
			step: compacted(&llm.Compaction{ClearedToolUseIDs: []string{}}), wantErr: llm.ErrOpaqueCompaction, calls: 1,
		},
		{
			name: "summary alone is accepted", mode: llm.CompactionTransparent, allow: true,
			step: compacted(&llm.Compaction{Summary: "earlier work"}), calls: 1,
		},
		{
			name: "cleared tool IDs alone are accepted", mode: llm.CompactionTransparent, allow: true,
			step: compacted(&llm.Compaction{ClearedToolUseIDs: []string{"toolu_1"}}), calls: 1,
		},
		{
			name: "transparent provider that did not compact is accepted", mode: llm.CompactionTransparent, allow: true,
			step: compacted(nil), calls: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := mock.New("m", tc.step).WithCaps(llm.Caps{Compaction: tc.mode})
			resp, err := llm.Complete(context.Background(), p, llm.Request{AllowCompaction: tc.allow})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr != nil && (resp.Text != "" || resp.Compaction != nil) {
				t.Errorf("a refused call returned content: %+v", resp)
			}
			if tc.wantErr == nil && resp.Text != "ok" {
				t.Errorf("resp.Text = %q, want ok", resp.Text)
			}
			if got := len(p.Requests()); got != tc.calls {
				t.Errorf("provider saw %d requests, want %d", got, tc.calls)
			}
		})
	}
}

func TestComplete_PassesProviderErrorsThrough(t *testing.T) {
	boom := &llm.Error{Retryable: true, Status: 529, Message: "overloaded"}
	p := mock.New("m", mock.Step{Err: boom})
	_, err := llm.Complete(context.Background(), p, llm.Request{})
	if !errors.Is(err, boom) || !llm.IsRetryable(err) {
		t.Fatalf("err = %v, want the provider's retryable error", err)
	}
	if llm.IsRetryable(errors.New("plain")) {
		t.Error("a plain error is not retryable")
	}
}
