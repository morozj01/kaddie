package redact

import (
	"slices"
	"strings"
	"testing"
)

func TestT32_KeyRuleWords(t *testing.T) {
	for key, want := range map[string][]string{
		"tokenSecretRef":                   {"token", "secret", "ref"},
		"APIKey":                           {"api", "key"},
		"apiKey":                           {"api", "key"},
		"PGPASSWORD":                       {"pgpassword"},
		"DB_PASSWORD":                      {"db", "password"},
		"private-key":                      {"private", "key"},
		"cert-manager.io/private-key-algo": {"cert", "manager", "io", "private", "key", "algo"},
		"oauth2Token":                      {"oauth", "2", "token"},
		"x-api-key":                        {"x", "api", "key"},
		"":                                 nil,
	} {
		if got := words(key); !slices.Equal(got, want) {
			t.Errorf("words(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestT32_KeyRuleClassify(t *testing.T) {
	tests := map[verdict][]string{
		strong: {
			"password", "passwd", "pwd", "secret", "token", "credential", "credentials", "dsn", "kubeconfig",
			"DB_PASSWORD", "PGPASSWORD", "clientSecret", "authToken", "private-key", "privateKey", "private_key",
			"apikey", "api_key", "apiKey", "APIKey", "x-api-key", "access-key", "accessKey", "accesskey", "secretKey",
			"secretkey", "connectionString", "connection_string", "example.com/api-token", "passwordFile",
		},
		weak: {
			"key", "auth", "authorization", "cert", "url", "uri", "webhook", "conn", "session", "signing", "salt",
			"webhookUrl", "dbUrl", "apiURL", "keyData", "sessionBlob", "cert-manager.io/ip-sans",
		},
		reference: {
			"name", "tokenSecretRef", "passwordSecretName", "secretName", "secretKeyRef", "serviceAccountName",
			"cert-manager.io/private-key-algorithm", "privateKeySize", "keyType", "token_type", "max_token_length",
		},
		plain: {
			"image", "replicas", "host", "username", "maxTokens", "monkey", "tokens", "value", "metadata",
			"env",
		},
	}
	for want, keys := range tests {
		for _, key := range keys {
			got := classify(key)
			if got != want {
				t.Errorf("classify(%q) = %d, want %d", key, got, want)
			}
		}
	}
}

func TestT32_EntropyTest(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  bool
	}{
		{"short", "Zx9Qm2Lk8Vb", false},
		{"long and uniform", strings.Repeat("a", 32), false},
		{"high-entropy token", "Zx9Qm2Lk8Vb4Nc7Rt5Yp1Wd6Hf3Jg0Sa", true},
		{"whitespace", "Zx9Qm2Lk8Vb4 Nc7Rt5Yp1Wd6Hf3Jg0Sa", false},
		{"hex over its lower threshold", "0123456789abcdef", true},
		{"hex under its threshold", "aabbccddaabbccdd", false},
		{"repetitive words", "databasedatabasedatabase", false},
		{"two characters repeated", "abababababababababab", false},
	} {
		if got := highEntropy(tc.value); got != tc.want {
			t.Errorf("%s: highEntropy(%q) = %v, want %v", tc.name, tc.value, got, tc.want)
		}
	}
}
