// Package prompts is the versioned prompt set shipped in the image (harness
// §4.8.2, Appendix B). The files under v1/ are the normative Appendix B text;
// every set is versioned and hashed, and the agent can't modify any of it.
package prompts

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

//go:embed v1/*.txt
var files embed.FS

// DefaultVersion is the only set v1 ships.
const DefaultVersion = "v1"

// Run-instruction sources, one run-<source>.txt each (Appendix B.2).
const (
	SourceHuman           = "human"
	SourceWatch           = "watch"
	SourceSchedule        = "schedule"
	SourceWebhook         = "webhook"
	SourceProposalOutcome = "proposal-outcome"
)

// Sources lists every source a set must carry run instructions for.
var Sources = []string{SourceHuman, SourceWatch, SourceSchedule, SourceWebhook, SourceProposalOutcome}

// BudgetPlaceholder is the one token wrapup.txt asks code to replace.
const BudgetPlaceholder = "<budget>"

// Set is one loaded prompt set.
type Set struct {
	Version string
	// System is part 1a (B.1).
	System string
	// Run holds part 1d (B.2) by source.
	Run map[string]string
	// WrapUp is B.4 with BudgetPlaceholder still in it.
	WrapUp string
	// Summarize is the summarization prompt (harness §4.6.2); empty until the
	// set carries summarize.txt.
	Summarize string
	// Hash is sha256 over every file of the set, in name order.
	Hash string
}

// Load reads the embedded set named version.
func Load(version string) (Set, error) {
	entries, err := fs.ReadDir(files, version)
	if err != nil {
		return Set{}, fmt.Errorf("prompt set %q is not shipped in this image", version)
	}
	text := map[string]string{}
	var names []string
	for _, e := range entries {
		b, err := fs.ReadFile(files, path.Join(version, e.Name()))
		if err != nil {
			return Set{}, err
		}
		text[e.Name()] = strings.TrimSuffix(string(b), "\n")
		names = append(names, e.Name())
	}
	sort.Strings(names)

	s := Set{Version: version, Run: map[string]string{}, Summarize: text["summarize.txt"]}
	h := sha256.New()
	for _, n := range names {
		fmt.Fprintf(h, "%s\x00%s\x00", n, text[n])
	}
	s.Hash = "sha256:" + hex.EncodeToString(h.Sum(nil))

	var missing []string
	need := func(name string) string {
		t, ok := text[name]
		if !ok || t == "" {
			missing = append(missing, name)
		}
		return t
	}
	s.System = need("system.txt")
	s.WrapUp = need("wrapup.txt")
	for _, src := range Sources {
		s.Run[src] = need("run-" + src + ".txt")
	}
	if len(missing) > 0 {
		return Set{}, fmt.Errorf("prompt set %s is missing %s", version, strings.Join(missing, ", "))
	}
	return s, nil
}

// RunInstructions returns part 1d for a source.
func (s Set) RunInstructions(source string) (string, error) {
	t, ok := s.Run[source]
	if !ok {
		return "", fmt.Errorf("prompt set %s has no run instructions for source %q", s.Version, source)
	}
	return t, nil
}

// WrapUpMessage is B.4 naming the spent budget.
func (s Set) WrapUpMessage(budget string) string {
	return strings.ReplaceAll(s.WrapUp, BudgetPlaceholder, budget)
}
