package authn

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/morozj01/kaddie/pkg/canonicaljson"
)

// MaxAssertionBytes bounds the encoded header value.
const MaxAssertionBytes = 8 << 10

var errInvalidAssertion = errors.New("invalid assertion")

var assertionFields = []string{"username", "uid", "groups", "extra"}

// EncodeAssertion returns the Kaddie-Assertion value for id: base64url, without
// padding, of its RFC 8785 canonical JSON. kaddie-ui and kaddie-sessions share
// it so the byte format can't drift.
func EncodeAssertion(id Identity) (string, error) {
	if id.Username == "" {
		return "", fmt.Errorf("%w: empty username", errInvalidAssertion)
	}
	if id.Groups == nil {
		id.Groups = []string{}
	}
	if id.Extra == nil {
		id.Extra = map[string][]string{}
	}
	raw, err := canonicaljson.Marshal(id)
	if err != nil {
		return "", err
	}
	out := base64.RawURLEncoding.EncodeToString(raw)
	if len(out) > MaxAssertionBytes {
		return "", fmt.Errorf("%w: %d bytes exceeds %d", errInvalidAssertion, len(out), MaxAssertionBytes)
	}
	return out, nil
}

// DecodeAssertion parses a Kaddie-Assertion value strictly: unpadded base64url,
// canonical-JSON-valid (no duplicate keys), exactly the four fields, no nulls.
func DecodeAssertion(s string) (Identity, error) {
	if len(s) > MaxAssertionBytes {
		return Identity{}, fmt.Errorf("%w: over %d bytes", errInvalidAssertion, MaxAssertionBytes)
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: not unpadded base64url", errInvalidAssertion)
	}
	canon, err := canonicaljson.Transform(raw)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: not JSON", errInvalidAssertion)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(canon, &fields); err != nil {
		return Identity{}, fmt.Errorf("%w: not an object", errInvalidAssertion)
	}
	if len(fields) != len(assertionFields) {
		return Identity{}, fmt.Errorf("%w: fields must be exactly %v", errInvalidAssertion, assertionFields)
	}
	for _, f := range assertionFields {
		v, ok := fields[f]
		if !ok || bytes.Equal(v, []byte("null")) {
			return Identity{}, fmt.Errorf("%w: field %q missing or null", errInvalidAssertion, f)
		}
	}
	var id Identity
	dec := json.NewDecoder(bytes.NewReader(canon))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&id); err != nil {
		return Identity{}, fmt.Errorf("%w: wrong field types", errInvalidAssertion)
	}
	if id.Username == "" {
		return Identity{}, fmt.Errorf("%w: empty username", errInvalidAssertion)
	}
	return id, nil
}
