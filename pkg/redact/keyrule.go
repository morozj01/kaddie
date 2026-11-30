package redact

// verdict is what the key rule says about a key.
type verdict int

const (
	// plain: no term matches; a value under it takes the signatures only.
	plain verdict = iota
	// weak: a weak term matches; a value is redacted only when it is
	// credential-shaped (a signature matches or it passes the entropy test).
	weak
	// strong: a strong term matches; a value is redacted unless empty.
	strong
	// reference: the key names a Secret instead of holding one (last word
	// ref or name), or its last word describes the value (metadataWords).
	// Never redacted, and neither are the name and key fields under it.
	reference
)

// strongTerms and weakTerms are the two tiers of base §10.3, as word lists.
var (
	strongTerms = [][]string{
		{"password"}, {"passwd"}, {"pwd"}, {"secret"}, {"token"}, {"credential"}, {"credentials"},
		{"private", "key"}, {"privatekey"}, {"apikey"}, {"api", "key"}, {"access", "key"},
		{"secret", "key"}, {"dsn"}, {"kubeconfig"}, {"connection", "string"},
	}
	weakTerms = [][]string{
		{"key"}, {"auth"}, {"cert"}, {"url"}, {"uri"}, {"webhook"}, {"conn"}, {"session"}, {"signing"}, {"salt"},
	}
	// referenceWords end a key that names a Secret: tokenSecretRef,
	// passwordSecretName, secretName.
	referenceWords = map[string]bool{"ref": true, "name": true}
	// metadataWords end a key that describes a credential without holding
	// it: cert-manager.io/private-key-algorithm, privateKey.size. Not in the
	// spec; it keeps the T32 non-secret corpus intact.
	metadataWords = map[string]bool{"algorithm": true, "encoding": true, "size": true, "type": true, "length": true, "policy": true}
)

// words splits key at camelCase, _, -, . and / boundaries, lower-cased.
// "tokenSecretRef" → token secret ref; "APIKey" → api key; "PGPASSWORD" →
// pgpassword.
func words(key string) []string {
	panic("unimplemented")
}

// classify applies the key rule's terms to key. A term matches consecutive
// words anywhere in the key; a one-word strong term also matches a word that
// ends with it (PGPASSWORD, clientsecret). Reference wins, then strong, then
// weak.
func classify(key string) verdict {
	panic("unimplemented")
}

// keyRule returns value as the key rule leaves it under key: signatures
// first, then a strong key replaces the whole value with a class tag, and a
// weak key does so when the value is credential-shaped. A URL value
// (scheme://...) loses only its userinfo password, under any key. An empty
// value is kept.
func (s *run) keyRule(key, value string, class Class) string {
	panic("unimplemented")
}
