package hosting

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

func (s *Service) ServeAssets(w http.ResponseWriter, r *http.Request, a App) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if name != "" && !portablePath(name) {
		http.NotFound(w, r)
		return
	}
	first := strings.ToLower(strings.SplitN(name, "/", 2)[0])
	if first == "workers" || first == "_platform" {
		http.NotFound(w, r)
		return
	}

	s.mu.RLock()
	locked := true
	defer func() {
		if locked {
			s.mu.RUnlock()
		}
	}()
	w.Header().Set("Cache-Control", "private, no-store")
	if !a.Enabled || a.ActiveVersion == "" {
		http.NotFound(w, r)
		return
	}
	root, err := os.OpenRoot(filepath.Join(s.versionPath(a.ID, a.ActiveVersion), "build"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	route := name
	if name == "" || strings.HasSuffix(r.URL.Path, "/") {
		name = path.Join(name, "index.html")
	}
	file, err := root.Open(name)
	if err == nil {
		info, statErr := file.Stat()
		if statErr != nil || !info.Mode().IsRegular() {
			file.Close()
			if statErr == nil && info.IsDir() {
				// Relative redirect keeps all navigation on the validated app origin.
				target := r.URL.EscapedPath() + "/"
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusPermanentRedirect)
				return
			}
			err = os.ErrNotExist
		}
	}
	if err != nil && a.SPA && path.Ext(route) == "" && strings.Contains(r.Header.Get("Accept"), "text/html") {
		name = "index.html"
		file, err = root.Open(name)
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	s.mu.RUnlock()
	locked = false
	// Pass the base name for MIME detection while retaining ordinary range support.
	http.ServeContent(w, r, path.Base(name), info.ModTime(), file)
}
