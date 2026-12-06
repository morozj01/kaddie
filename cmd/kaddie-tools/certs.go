package main

import (
	"crypto/tls"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// certFiles serves the key pair mounted from the Secret kaddie-tools-tls and
// picks up a renewal when the file changes.
type certFiles struct {
	crt, key string

	mu   sync.Mutex
	cert *tls.Certificate
	mod  time.Time
}

func newCertFiles(dir string) (*certFiles, error) {
	c := &certFiles{crt: filepath.Join(dir, "tls.crt"), key: filepath.Join(dir, "tls.key")}
	if _, err := c.get(nil); err != nil {
		return nil, fmt.Errorf("TLS key pair in %s: %w", dir, err)
	}
	return c, nil
}

func (c *certFiles) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fi, err := os.Stat(c.crt)
	if err != nil {
		if c.cert != nil {
			return c.cert, nil
		}
		return nil, err
	}
	if c.cert != nil && fi.ModTime().Equal(c.mod) {
		return c.cert, nil
	}
	pair, err := tls.LoadX509KeyPair(c.crt, c.key)
	if err != nil {
		if c.cert != nil {
			return c.cert, nil
		}
		return nil, err
	}
	c.cert, c.mod = &pair, fi.ModTime()
	return c.cert, nil
}
