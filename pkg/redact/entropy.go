package redact

import (
	"math"
	"unicode"
	"unicode/utf8"
)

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
	if utf8.RuneCountInString(v) < entropyMinLen {
		return false
	}
	counts := map[rune]int{}
	total := 0
	hex := true
	for _, r := range v {
		if unicode.IsSpace(r) {
			return false
		}
		if !isHexDigit(r) {
			hex = false
		}
		counts[r]++
		total++
	}
	var bits float64
	for _, n := range counts {
		p := float64(n) / float64(total)
		bits -= p * math.Log2(p)
	}
	if hex {
		return bits >= entropyHexMin
	}
	return bits >= entropyMin
}

func isHexDigit(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
}
