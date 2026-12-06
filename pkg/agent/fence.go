package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Attr is one attribute of a data fence, kept in order so a fence renders the
// same way every time.
type Attr struct{ Key, Value string }

// Fence wraps data in the data block of base §10.4: <data-H kind="..." ...>,
// where H is the first 12 hex characters of sha256(content). The tag is a
// function of the content, so the content can't forge its own closing tag, and
// the same content always renders the same way (prompt caching, HT27).
func Fence(kind string, attrs []Attr, content string) string {
	sum := sha256.Sum256([]byte(content))
	tag := "data-" + hex.EncodeToString(sum[:])[:12]
	var b strings.Builder
	b.WriteString("<" + tag + ` kind="` + attrValue(kind) + `"`)
	for _, a := range attrs {
		b.WriteString(" " + attrValue(a.Key) + `="` + attrValue(a.Value) + `"`)
	}
	b.WriteString(">\n" + content + "\n</" + tag + ">")
	return b.String()
}

// attrValue keeps an attribute to characters that can't end it. Values come
// from code and from names the model or the cluster chose.
func attrValue(s string) string {
	const maxAttr = 128
	out := make([]byte, 0, min(len(s), maxAttr))
	for i := 0; i < len(s) && len(out) < maxAttr; i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', strings.IndexByte("._:/@-+", c) >= 0:
			out = append(out, c)
		default:
			out = append(out, '_')
		}
	}
	return string(out)
}
