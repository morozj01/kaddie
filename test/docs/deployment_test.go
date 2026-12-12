// Package docs checks the repository's deployment documents against what they
// point at.
package docs

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

var (
	row      = regexp.MustCompile(`^\| (\d+) \|`)
	later    = regexp.MustCompile(`later release, T\d+\.\d+`)
	codePath = regexp.MustCompile("`((?:charts|test|docs|deploy)/[^`\\s;]+)`")
	mdLink   = regexp.MustCompile(`\]\(([^)#]+\.md)(?:#[^)]*)?\)`)
)

// Every statement the specs require of the deployment docs is ticked or marked
// with the task of the release that covers it, and each file it points at exists.
func TestDeploymentChecklist_EveryRowIsTickedOrNamesItsLaterRelease(t *testing.T) {
	raw := string(testutil.MustRead("docs", "deployment.md"))
	rows := 0
	for _, line := range strings.Split(raw, "\n") {
		if !row.MatchString(line) {
			continue
		}
		rows++
		cells := strings.Split(line, "|")
		if len(cells) < 7 {
			t.Errorf("row has %d cells: %s", len(cells), line)
			continue
		}
		status := cells[4]
		ticked := strings.Contains(status, "[x]")
		if !ticked && !later.MatchString(status) {
			t.Errorf("row %s is neither ticked nor 'later release, T<n>.<n>': %s", strings.TrimSpace(cells[1]), strings.TrimSpace(status))
		}
	}
	if rows < 20 {
		t.Fatalf("the checklist has %d rows", rows)
	}
	for _, m := range codePath.FindAllStringSubmatch(raw, -1) {
		if strings.ContainsAny(m[1], "*<") {
			continue
		}
		if _, err := os.Stat(testutil.Path(strings.Split(strings.TrimRight(m[1], "/"), "/")...)); err != nil {
			t.Errorf("deployment.md names %s, which does not exist", m[1])
		}
	}
	for _, m := range mdLink.FindAllStringSubmatch(raw, -1) {
		if _, err := os.Stat(testutil.Path("docs", m[1])); err != nil {
			t.Errorf("deployment.md links %s, which does not exist", m[1])
		}
	}
}
