package redact

import (
	"regexp"
	"strings"
)

// signature is one credential pattern of base §10.3. span is the capture
// group replaced by the tag; 0 replaces the whole match.
type signature struct {
	class Class
	re    *regexp.Regexp
	span  int
}

func sig(class Class, pattern string, span int) signature {
	return signature{class: class, re: regexp.MustCompile(pattern), span: span}
}

// signatures is the fixed table, applied in order. A PEM BEGIN line with no
// END line (a truncated log) redacts to the end of the text.
var signatures = []signature{
	sig(ClassPEM, `(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----|\z)`, 0),
	sig(ClassJWT, `eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`, 0),
	sig(ClassAuthHeader, `(?i)\b(?:bearer|basic)\s+([A-Za-z0-9._~+/=-]{8,})`, 1),
	sig(ClassURIPassword, `[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]*:([^/\s@]+)@`, 1),

	sig(ClassCloudKey, `A(?:KIA|SIA)[0-9A-Z]{16}`, 0),
	sig(ClassCloudKey, `AIza[0-9A-Za-z_-]{35}`, 0),
	sig(ClassCloudKey, `gh[pousr]_[A-Za-z0-9]{36,}`, 0),
	sig(ClassCloudKey, `github_pat_[A-Za-z0-9_]{22,}`, 0),
	sig(ClassCloudKey, `glpat-[A-Za-z0-9_-]{20,}`, 0),
	sig(ClassCloudKey, `xox[abposr]-[A-Za-z0-9-]{10,}`, 0),
	sig(ClassCloudKey, `https://hooks\.slack\.com/services/[A-Za-z0-9/_.~%-]+`, 0),
	sig(ClassCloudKey, `(?:sk|rk)_live_[A-Za-z0-9]{16,}`, 0),
	sig(ClassCloudKey, `sk-ant-[A-Za-z0-9_-]{20,}`, 0),
	sig(ClassCloudKey, `\bsk-[A-Za-z0-9]{20,}`, 0),
	sig(ClassCloudKey, `npm_[A-Za-z0-9]{36}`, 0),
	sig(ClassCloudKey, `(?i)(?:AccountKey|SharedAccessKey)=([^;\s"']+)`, 1),
}

// signatures replaces every signature match in text with its tag. A span
// that is already a tag is left alone, so running it twice changes nothing.
func (s *run) signatures(text string) string {
	for _, sg := range signatures {
		text = s.replaceSpans(sg, text)
	}
	return text
}

func (s *run) replaceSpans(sg signature, text string) string {
	matches := sg.re.FindAllStringSubmatchIndex(text, -1)
	if matches == nil {
		return text
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		start, end := m[2*sg.span], m[2*sg.span+1]
		if start < 0 || start == end {
			continue
		}
		raw := text[start:end]
		if tagPattern.MatchString(raw) {
			continue
		}
		b.WriteString(text[last:start])
		b.WriteString(s.tag(sg.class, raw))
		last = end
	}
	b.WriteString(text[last:])
	return b.String()
}

// matchesSignature reports whether any signature matches text.
func matchesSignature(text string) bool {
	for _, sg := range signatures {
		if sg.re.MatchString(text) {
			return true
		}
	}
	return false
}
