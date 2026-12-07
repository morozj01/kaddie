package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// KeyRefreshInterval is the least time between two fetches of the issuer's
// JWKS triggered by tokens (ui §8.4).
const KeyRefreshInterval = 5 * time.Minute

const maxJWKSBytes = 1 << 20

var errKeysUnavailable = errors.New("the issuer's signing keys are unavailable")

var asymmetricSigningAlgs = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512,
	jose.ES256, jose.ES384, jose.ES512,
	jose.PS256, jose.PS384, jose.PS512,
	jose.EdDSA,
}

type keySet struct {
	url   string
	fetch func(ctx context.Context, url string) ([]byte, error)
	now   func() time.Time

	fetchMu sync.Mutex

	mu          sync.RWMutex
	keys        []jose.JSONWebKey
	lastAttempt time.Time
}

func newKeySet(url string, client *http.Client, now func() time.Time) *keySet {
	return &keySet{url: url, now: now, fetch: func(ctx context.Context, url string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, maxJWKSBytes))
	}}
}

func (k *keySet) Load(ctx context.Context) error {
	k.fetchMu.Lock()
	defer k.fetchMu.Unlock()
	return k.refresh(ctx)
}

func (k *keySet) refresh(ctx context.Context) error {
	k.mu.Lock()
	k.lastAttempt = k.now()
	k.mu.Unlock()
	raw, err := k.fetch(ctx, k.url)
	if err != nil {
		return fmt.Errorf("fetching the JWKS: %w", err)
	}
	var set jose.JSONWebKeySet
	if err := json.Unmarshal(raw, &set); err != nil {
		return fmt.Errorf("parsing the JWKS: %w", err)
	}
	var keys []jose.JSONWebKey
	for _, key := range set.Keys {
		if key.Use != "enc" && key.Valid() && key.IsPublic() {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return errors.New("the JWKS holds no usable signing key")
	}
	k.mu.Lock()
	k.keys = keys
	k.mu.Unlock()
	return nil
}

func (k *keySet) VerifySignature(ctx context.Context, jwt string) ([]byte, error) {
	jws, err := jose.ParseSignedCompact(jwt, asymmetricSigningAlgs)
	if err != nil {
		return nil, errors.New("malformed token")
	}
	if len(jws.Signatures) != 1 {
		return nil, errors.New("tokens with several signatures are not accepted")
	}
	kid := jws.Signatures[0].Header.KeyID
	if payload, ok := k.verifyWith(jws, kid); ok {
		return payload, nil
	}
	if k.knows(kid) {
		return nil, errors.New("failed to verify the token signature")
	}
	k.fetchMu.Lock()
	defer k.fetchMu.Unlock()
	if payload, ok := k.verifyWith(jws, kid); ok {
		return payload, nil
	}
	k.mu.RLock()
	last, have := k.lastAttempt, len(k.keys) > 0
	k.mu.RUnlock()
	if !last.IsZero() && k.now().Sub(last) < KeyRefreshInterval && have {
		return nil, errors.New("failed to verify the token signature: unknown key")
	}
	if err := k.refresh(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", errKeysUnavailable, err)
	}
	if payload, ok := k.verifyWith(jws, kid); ok {
		return payload, nil
	}
	return nil, errors.New("failed to verify the token signature")
}

func (k *keySet) snapshot() []jose.JSONWebKey {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.keys
}

func (k *keySet) knows(kid string) bool {
	return kid != "" && slices.ContainsFunc(k.snapshot(), func(key jose.JSONWebKey) bool { return key.KeyID == kid })
}

func (k *keySet) verifyWith(jws *jose.JSONWebSignature, kid string) ([]byte, bool) {
	for _, key := range k.snapshot() {
		if kid != "" && key.KeyID != kid {
			continue
		}
		if payload, err := jws.Verify(&key); err == nil {
			return payload, true
		}
	}
	return nil, false
}
