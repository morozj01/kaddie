package session_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/session"
)

func TestValidateAgentDraft(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	long := "a" + strings.Repeat("b", 63)

	valid := map[string]session.Draft{
		"llm_turn":              {Type: "llm_turn", Data: raw(`{"model":"m"}`)},
		"tool_result":           {Type: "tool_result", Data: raw(`{}`)},
		"context_assembled":     {Type: "context_assembled", Data: raw(`{}`)},
		"compaction":            {Type: "compaction", Data: raw(`{"kind":"Cleared"}`)},
		"case_file":             {Type: "case_file", Data: raw(`{"version":1}`)},
		"budget_hit":            {Type: "budget_hit", Data: raw(`{}`)},
		"proposal_update":       {Type: "proposal_update", Data: raw(`{}`)},
		"run_resumed":           {Type: "run_resumed", Data: raw(`{}`)},
		"unknown well-formed":   {Type: "future_thing2", Data: raw(`{"x":[1]}`)},
		"64 char type":          {Type: long, Data: raw(`{}`)},
		"tool_call minimal":     {Type: "tool_call", Data: raw(`{"tool":"get_resource"}`)},
		"tool_call full":        {Type: "tool_call", Data: raw(`{"namespaces":["a","b"],"clusterWide":false,"objects":[{"apiGroup":"","kind":"Pod","namespace":"a","name":"p"}]}`)},
		"tool_call cluster obj": {Type: "tool_call", Data: raw(`{"objects":[{"apiGroup":"","kind":"Node","namespace":"","name":"n1"}]}`)},
		"proposal_created":      {Type: "proposal_created", Data: raw(`{"name":"prop-1","evidence":[{"apiGroup":"apps","kind":"Deployment","namespace":"a","name":"d"}]}`)},
		"proposal no evidence":  {Type: "proposal_created", Data: raw(`{"name":"prop-1","spec":{}}`)},
	}
	for name, d := range valid {
		if err := session.ValidateAgentDraft(d); err != nil {
			t.Errorf("%s: unexpected error %v", name, err)
		}
	}

	invalid := map[string]session.Draft{
		"session_started":     {Type: "session_started", Data: raw(`{}`)},
		"message":             {Type: "message", Data: raw(`{}`)},
		"signal":              {Type: "signal", Data: raw(`{}`)},
		"run_queued":          {Type: "run_queued", Data: raw(`{}`)},
		"run_claimed":         {Type: "run_claimed", Data: raw(`{}`)},
		"run_ended":           {Type: "run_ended", Data: raw(`{}`)},
		"note":                {Type: "note", Data: raw(`{}`)},
		"empty type":          {Type: "", Data: raw(`{}`)},
		"upper case":          {Type: "Tool_Call", Data: raw(`{}`)},
		"leading digit":       {Type: "1call", Data: raw(`{}`)},
		"leading underscore":  {Type: "_call", Data: raw(`{}`)},
		"hyphen":              {Type: "tool-call", Data: raw(`{}`)},
		"65 chars":            {Type: long + "c", Data: raw(`{}`)},
		"data array":          {Type: "llm_turn", Data: raw(`[]`)},
		"data string":         {Type: "llm_turn", Data: raw(`"x"`)},
		"data null":           {Type: "llm_turn", Data: raw(`null`)},
		"data missing":        {Type: "llm_turn"},
		"data not json":       {Type: "llm_turn", Data: raw(`{`)},
		"data duplicate keys": {Type: "llm_turn", Data: raw(`{"a":1,"a":2}`)},
		"namespaces string":   {Type: "tool_call", Data: raw(`{"namespaces":"a"}`)},
		"namespace not str":   {Type: "tool_call", Data: raw(`{"namespaces":["a",3]}`)},
		"namespace empty":     {Type: "tool_call", Data: raw(`{"namespaces":[""]}`)},
		"clusterWide string":  {Type: "tool_call", Data: raw(`{"clusterWide":"yes"}`)},
		"objects object":      {Type: "tool_call", Data: raw(`{"objects":{"kind":"Pod"}}`)},
		"object no kind":      {Type: "tool_call", Data: raw(`{"objects":[{"namespace":"a","name":"p"}]}`)},
		"object no name":      {Type: "tool_call", Data: raw(`{"objects":[{"kind":"Pod"}]}`)},
		"object null":         {Type: "tool_call", Data: raw(`{"objects":[null]}`)},
		"object field type":   {Type: "tool_call", Data: raw(`{"objects":[{"kind":"Pod","name":5}]}`)},
		"proposal no name":    {Type: "proposal_created", Data: raw(`{"evidence":[]}`)},
		"proposal name num":   {Type: "proposal_created", Data: raw(`{"name":7}`)},
		"evidence string":     {Type: "proposal_created", Data: raw(`{"name":"p","evidence":"x"}`)},
		"evidence bad object": {Type: "proposal_created", Data: raw(`{"name":"p","evidence":[{"kind":"Pod"}]}`)},
	}
	for name, d := range invalid {
		if err := session.ValidateAgentDraft(d); !errors.Is(err, session.ErrInvalidRecord) {
			t.Errorf("%s: err = %v, want ErrInvalidRecord", name, err)
		}
	}
}

func TestReservedTypes(t *testing.T) {
	want := []string{"session_started", "message", "signal", "run_queued", "run_claimed", "run_ended", "note"}
	got := session.ReservedTypes()
	if len(got) != len(want) {
		t.Fatalf("reserved = %v", got)
	}
	for _, w := range want {
		if !session.IsReserved(w) {
			t.Errorf("%s not reserved", w)
		}
	}
	got[0] = "mutated"
	if !session.IsReserved("session_started") {
		t.Error("ReservedTypes exposed the internal slice")
	}
}

func TestEnumsAndReasons(t *testing.T) {
	if !session.SourceHuman.Valid() || session.Source("x").Valid() {
		t.Error("Source.Valid")
	}
	if !session.QueuedByTrigger.Valid() || session.QueuedBy("").Valid() {
		t.Error("QueuedBy.Valid")
	}
	if !session.OutcomeAborted.Valid() || session.Outcome("Queued").Valid() {
		t.Error("Outcome.Valid")
	}
	if !session.IntegrityFailed.Valid() || session.Integrity("bad").Valid() {
		t.Error("Integrity.Valid")
	}
	for _, s := range []session.RunState{session.RunStateQueued, session.RunStateClaimed, session.RunStateRunning} {
		if !s.Valid() || s.Terminal() {
			t.Errorf("%s should be a non-terminal state", s)
		}
	}
	for _, s := range []session.RunState{session.RunStateCompleted, session.RunStateFailed, session.RunStateAborted} {
		if !s.Valid() || !s.Terminal() {
			t.Errorf("%s should be a terminal state", s)
		}
	}
	if session.RunState("Expired").Valid() {
		t.Error("Expired must not be a run state")
	}
	for r, ok := range map[string]bool{"LeaseLost": true, "ResumeLimit": true, "a": true, "": false, "Lease_Lost": false, "Lease1": false, strings.Repeat("a", 65): false} {
		if session.ValidReason(r) != ok {
			t.Errorf("ValidReason(%q) = %v", r, !ok)
		}
	}
}

func TestTitles(t *testing.T) {
	long := strings.Repeat("é", 130)
	if got := session.MessageTitle(long); got != strings.Repeat("é", 120) {
		t.Errorf("title of long message has %d runes", len([]rune(got)))
	}
	if got := session.MessageTitle("short"); got != "short" {
		t.Errorf("got %q", got)
	}
	if got := session.MessageTitle(strings.Repeat("x", 120)); len(got) != 120 {
		t.Errorf("exact length truncated to %d", len(got))
	}
	if got := session.MessageTitle(""); got != "" {
		t.Errorf("got %q", got)
	}

	obj := &session.ObjectRef{APIGroup: "apps", Kind: "Deployment", Namespace: "shop", Name: "web"}
	if got := session.TriggerTitle("crashloop", obj); got != "crashloop: Deployment/shop/web" {
		t.Errorf("got %q", got)
	}
	node := &session.ObjectRef{Kind: "Node", Name: "n1"}
	if got := session.TriggerTitle("nodes", node); got != "nodes: Node/n1" {
		t.Errorf("got %q", got)
	}
	if got := session.TriggerTitle("nightly", nil); got != "nightly" {
		t.Errorf("got %q", got)
	}
}
