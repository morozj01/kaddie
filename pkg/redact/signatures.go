package redact

import "regexp"

// signature is one credential pattern of base §10.3. span is the capture
// group replaced by the tag; 0 replaces the whole match.
type signature struct {
	class Class
	re    *regexp.Regexp
	span  int
}

// signatures is the fixed table, applied in order. A PEM BEGIN line with no
// END line (a truncated log) redacts to the end of the text.
var signatures = []signature{
	// TODO(T3.1): pem (BEGIN..END PRIVATE KEY, PGP PRIVATE KEY BLOCK, and
	// BEGIN with no END), jwt, auth-header (span = the token),
	// uri-password (span = the password), every cloud-key pattern
	// (AccountKey= and SharedAccessKey=: span = the value).
}

// signatures replaces every signature match in text with its tag.
func (s *run) signatures(text string) string {
	panic("unimplemented")
}

// matchesSignature reports whether any signature matches text.
func matchesSignature(text string) bool {
	panic("unimplemented")
}

var _ = regexp.MustCompile
