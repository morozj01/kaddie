package upstream

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"time"
)

// TokenFile reads a projected ServiceAccount token. The kubelet rotates the
// file in place, so the token is re-read whenever the file changes and never
// held past that.
type TokenFile struct {
	path string

	mu   sync.Mutex
	mod  time.Time
	size int64
	tok  string
}

func NewTokenFile(path string) *TokenFile { return &TokenFile{path: path} }

// Path is the file, for messages.
func (f *TokenFile) Path() string { return f.path }

// Token returns the current token. The error names the file, never its content.
func (f *TokenFile) Token() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fi, err := os.Stat(f.path)
	if err != nil {
		return "", fmt.Errorf("token file %s: %s", f.path, cause(err))
	}
	if f.tok != "" && fi.ModTime().Equal(f.mod) && fi.Size() == f.size {
		return f.tok, nil
	}
	b, err := os.ReadFile(f.path)
	if err != nil {
		return "", fmt.Errorf("token file %s: %s", f.path, cause(err))
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("token file %s is empty", f.path)
	}
	f.tok, f.mod, f.size = tok, fi.ModTime(), fi.Size()
	return tok, nil
}

func cause(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
