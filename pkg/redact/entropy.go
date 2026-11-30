package redact

// Entropy test thresholds (base §10.3), tuned against test/corpus (T32).
const (
	entropyMinLen = 16
	entropyHexMin = 3.0
	entropyMin    = 3.5
)

// highEntropy reports whether v is credential-shaped by entropy: at least
// entropyMinLen characters, no whitespace, and Shannon entropy per character
// of at least entropyHexMin when every character is a hex digit, entropyMin
// otherwise. It applies only under a weak key, never to a bare string.
func highEntropy(v string) bool {
	panic("unimplemented")
}
