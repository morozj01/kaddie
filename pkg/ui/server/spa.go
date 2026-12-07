package server

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

const (
	assetsPrefix = "assets/"
	immutable    = "public, max-age=31536000, immutable"
	revalidate   = "no-cache"
)

// Vite writes content-hashed files under assets/, so they can be cached as
// immutable.
func spaHandler(web fs.FS) (http.Handler, error) {
	index, err := fs.ReadFile(web, "index.html")
	if err != nil {
		return nil, fmt.Errorf("embedded SPA has no index.html (run make web): %w", err)
	}
	serveIndex := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", revalidate)
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		isFile := name != "" && name != "index.html" && fileExists(web, name)
		switch {
		case isFile:
			cache := revalidate
			if strings.HasPrefix(name, assetsPrefix) {
				cache = immutable
			}
			w.Header().Set("Cache-Control", cache)
			// name is path.Clean'ed and rooted in the embedded FS, which cannot escape it.
			http.ServeFileFS(w, r, web, name) //nolint:gosec // G703: see above.
		case strings.HasPrefix(name, assetsPrefix):
			http.NotFound(w, r)
		default:
			serveIndex(w, r)
		}
	}), nil
}

func fileExists(web fs.FS, name string) bool {
	fi, err := fs.Stat(web, name)
	return err == nil && !fi.IsDir()
}
