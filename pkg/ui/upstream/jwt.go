package upstream

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Claims are the two JWT claims kaddie-ui reads without verifying the
// signature: aud, to check what a mounted token is bound to, and exp, to cap
// how long an identity review is cached.
type Claims struct {
	Audience []string
	Expiry   time.Time
	HasExp   bool
}

// UnverifiedClaims decodes the payload of a compact JWT.
func UnverifiedClaims(token string) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, errors.New("not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return Claims{}, errors.New("JWT payload is not base64url")
	}
	var raw struct {
		Aud json.RawMessage `json:"aud"`
		Exp json.Number     `json:"exp"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return Claims{}, errors.New("JWT payload is not JSON")
	}
	var c Claims
	if len(raw.Aud) > 0 {
		var one string
		var many []string
		switch {
		case json.Unmarshal(raw.Aud, &one) == nil:
			c.Audience = []string{one}
		case json.Unmarshal(raw.Aud, &many) == nil:
			c.Audience = many
		default:
			return Claims{}, errors.New("JWT aud is neither a string nor a list")
		}
	}
	if raw.Exp != "" {
		if f, err := raw.Exp.Float64(); err == nil {
			c.Expiry, c.HasExp = time.Unix(int64(f), 0), true
		}
	}
	return c, nil
}
