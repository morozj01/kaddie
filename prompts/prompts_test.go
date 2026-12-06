package prompts_test

import (
	"strings"
	"testing"

	"github.com/morozj01/kaddie/prompts"
)

func TestLoadV1CarriesEverySourceAndHashesStably(t *testing.T) {
	a, err := prompts.Load(prompts.DefaultVersion)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := prompts.Load(prompts.DefaultVersion)
	if a.Hash != b.Hash || !strings.HasPrefix(a.Hash, "sha256:") {
		t.Errorf("hash %q is not stable", a.Hash)
	}
	for _, src := range prompts.Sources {
		got, err := a.RunInstructions(src)
		if err != nil || got == "" {
			t.Errorf("source %s: %q, %v", src, got, err)
		}
	}
	if _, err := a.RunInstructions("cron"); err == nil {
		t.Error("an unknown source has run instructions")
	}
	if !strings.HasPrefix(a.System, "You are the reasoning component of an SRE operator") {
		t.Errorf("system prompt starts %q", a.System[:40])
	}
}

func TestWrapUpMessageNamesTheBudget(t *testing.T) {
	s, _ := prompts.Load(prompts.DefaultVersion)
	got := s.WrapUpMessage("maxTurns")
	want := "The run's maxTurns budget is spent. Do not call any tool except update_case_file; any other call will be refused. If your case file needs it, update it now. Then write your summary for a person, as REPORTING describes."
	if got != want {
		t.Errorf("wrap-up message\n got %q\nwant %q", got, want)
	}
}

func TestLoadRefusesAnUnshippedSet(t *testing.T) {
	if _, err := prompts.Load("v9"); err == nil {
		t.Error("v9 loaded")
	}
}
