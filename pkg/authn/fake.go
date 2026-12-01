package authn

import (
	"context"
	"sync"

	authzv1 "k8s.io/api/authorization/v1"
)

// TokenCall is one review a FakeTokenReviewer received.
type TokenCall struct {
	Token     string
	Audiences []string
}

// FakeTokenReviewer answers from a table of what the API server would report
// for audience kaddie-sessions. A token not in Tokens is unauthenticated.
type FakeTokenReviewer struct {
	mu     sync.Mutex
	Tokens map[string]TokenStatus
	Err    error
	calls  []TokenCall
}

func (f *FakeTokenReviewer) Review(_ context.Context, token string, audiences []string) (TokenStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, TokenCall{token, audiences})
	if f.Err != nil {
		return TokenStatus{}, f.Err
	}
	return f.Tokens[token], nil
}

// Calls returns the reviews received so far, in order.
func (f *FakeTokenReviewer) Calls() []TokenCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]TokenCall(nil), f.calls...)
}

// FakeAccessReviewer allows what Decide allows, or nothing without it.
type FakeAccessReviewer struct {
	mu     sync.Mutex
	Decide func(authzv1.SubjectAccessReviewSpec) (bool, error)
	calls  []authzv1.SubjectAccessReviewSpec
}

func (f *FakeAccessReviewer) Review(_ context.Context, spec authzv1.SubjectAccessReviewSpec) (bool, error) {
	f.mu.Lock()
	f.calls = append(f.calls, spec)
	decide := f.Decide
	f.mu.Unlock()
	if decide == nil {
		return false, nil
	}
	return decide(spec)
}

// Calls returns the reviews made so far, in order.
func (f *FakeAccessReviewer) Calls() []authzv1.SubjectAccessReviewSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]authzv1.SubjectAccessReviewSpec(nil), f.calls...)
}
