package authn

import (
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestAssertion_RoundTrip(t *testing.T) {
	ids := []Identity{
		{Username: "oidc:alice@example.com", UID: "u-1", Groups: []string{"oidc:sre", "system:authenticated"}, Extra: map[string][]string{"scopes.authorization.openshift.io": {"a", "b"}}},
		{Username: "bob", Groups: []string{}, Extra: map[string][]string{}},
	}
	for _, id := range ids {
		enc, err := EncodeAssertion(id)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(enc, "=+/") {
			t.Errorf("assertion %q is not unpadded base64url", enc)
		}
		got, err := DecodeAssertion(enc)
		if err != nil {
			t.Fatalf("decode %+v: %v", id, err)
		}
		if !reflect.DeepEqual(got, id) {
			t.Errorf("round trip = %+v, want %+v", got, id)
		}
	}
}

func TestAssertion_EncodesCanonicalJSON(t *testing.T) {
	enc, err := EncodeAssertion(Identity{Username: "a", UID: "u", Groups: []string{"g"}, Extra: map[string][]string{"z": {"1"}, "b": {"2"}}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(enc)
	want := `{"extra":{"b":["2"],"z":["1"]},"groups":["g"],"uid":"u","username":"a"}`
	if string(raw) != want {
		t.Errorf("payload = %s, want %s", raw, want)
	}
}

func TestAssertion_NilCollectionsEncodeAsEmpty(t *testing.T) {
	enc, err := EncodeAssertion(Identity{Username: "a"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(enc)
	if want := `{"extra":{},"groups":[],"uid":"","username":"a"}`; string(raw) != want {
		t.Errorf("payload = %s, want %s", raw, want)
	}
}

func TestAssertion_SizeLimit(t *testing.T) {
	big := Identity{Username: "a", Groups: []string{strings.Repeat("g", MaxAssertionBytes)}}
	if _, err := EncodeAssertion(big); !errors.Is(err, errInvalidAssertion) {
		t.Errorf("encode over the limit: err = %v", err)
	}
	if _, err := DecodeAssertion(strings.Repeat("A", MaxAssertionBytes+1)); !errors.Is(err, errInvalidAssertion) {
		t.Errorf("decode over the limit: err = %v", err)
	}
	if _, err := EncodeAssertion(Identity{}); !errors.Is(err, errInvalidAssertion) {
		t.Errorf("empty username: err = %v", err)
	}
}

func TestAssertion_DecodeRejectsMalformed(t *testing.T) {
	b64 := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	valid := `{"username":"a","uid":"","groups":[],"extra":{}}`
	cases := map[string]string{
		"padding":           base64.URLEncoding.EncodeToString([]byte(`{"username":"a","uid":"","groups":[],"extra":{}} `)),
		"std alphabet":      strings.ReplaceAll(b64(`{"username":"a>>>","uid":"","groups":[],"extra":{}}`), "-", "+"),
		"not base64":        "!!!",
		"not json":          b64("hello"),
		"trailing data":     b64(valid + `{}`),
		"array":             b64(`[]`),
		"unknown field":     b64(`{"username":"a","uid":"","groups":[],"extra":{},"admin":true}`),
		"case-folded key":   b64(`{"Username":"a","uid":"","groups":[],"extra":{}}`),
		"missing uid":       b64(`{"username":"a","groups":[],"extra":{}}`),
		"null groups":       b64(`{"username":"a","uid":"","groups":null,"extra":{}}`),
		"null extra":        b64(`{"username":"a","uid":"","groups":[],"extra":null}`),
		"duplicate key":     b64(`{"username":"a","username":"b","uid":"","groups":[],"extra":{}}`),
		"empty username":    b64(`{"username":"","uid":"","groups":[],"extra":{}}`),
		"groups wrong type": b64(`{"username":"a","uid":"","groups":"sre","extra":{}}`),
		"extra wrong type":  b64(`{"username":"a","uid":"","groups":[],"extra":{"k":"v"}}`),
		"empty":             "",
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeAssertion(in); !errors.Is(err, errInvalidAssertion) {
				t.Errorf("DecodeAssertion accepted it or failed oddly: err = %v", err)
			}
		})
	}
	if _, err := DecodeAssertion(b64(valid)); err != nil {
		t.Errorf("control case rejected: %v", err)
	}
}
