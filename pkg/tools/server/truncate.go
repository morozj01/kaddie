package server

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

// marker is §10.4's line, verbatim.
func marker(omitted, total int) string {
	return fmt.Sprintf("[kaddie-tools: result truncated, %d of %d bytes omitted. Narrow the query (shorter range, more filters, a limit) to see the rest.]", omitted, total)
}

// truncate cuts content to at most max bytes, marker included (§10.4). It
// cuts at the last whole UTF-8 character that fits and puts the marker on its
// own line. omitted is how many bytes of content were cut.
func truncate(content string, max int) (out string, omitted int) {
	total := len(content)
	if total <= max {
		return content, 0
	}
	room := max - len(marker(total, total)) - 1
	if room < 0 {
		room = 0
	}
	keep := room
	for keep > 0 && !utf8.RuneStart(content[keep]) {
		keep--
	}
	omitted = total - keep
	var b strings.Builder
	b.WriteString(content[:keep])
	b.WriteByte('\n')
	b.WriteString(marker(omitted, total))
	return b.String(), omitted
}

func isProposalCreated(def api.ToolDef, res catalog.Result) bool {
	return def.Kind == api.KindBuiltin && def.Source == "" && res.ContentType == api.ContentTypeProposalCreated
}
