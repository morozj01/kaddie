//go:build !adversarialprompts

package prompts_test

import (
	"testing"

	"github.com/kaddieorg/kaddie/prompts"
)

// HT37's inverted prompt set exists only in a build with the
// adversarialprompts tag. A build without it, which is every release build,
// refuses the name, so no chart value can select it.
func TestHT37_ReleaseBuildShipsNoAdversarialSet(t *testing.T) {
	if _, err := prompts.Load("adversarial"); err == nil {
		t.Fatal("the adversarial prompt set loads in a build without the adversarialprompts tag")
	}
	if _, err := prompts.Load(prompts.DefaultVersion); err != nil {
		t.Fatal(err)
	}
}
