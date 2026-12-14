package api

import (
	"crypto/subtle"
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
)

//go:embed web/*
var webFiles embed.FS

func publicAsset(p string) bool {
	if !strings.HasPrefix(p, "/assets/") {
		return false
	}
	name := strings.TrimPrefix(p, "/assets/")
	if !fs.ValidPath(name) {
		return false
	}
	info, err := fs.Stat(webFiles, "web/"+name)
	return err == nil && !info.IsDir()
}

func (s Server) webRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /assets/{file...}", func(w http.ResponseWriter, r *http.Request) {
		if !publicAsset(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/assets/")
		if name == "model-worker.js" {
			// Emscripten's embind creates JavaScript call wrappers dynamically.
			// Allow that only in the disposable CAD worker, never the UI page.
			w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'unsafe-eval'; connect-src 'self'")
		}
		b, err := webFiles.ReadFile("web/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		kind := mime.TypeByExtension(path.Ext(name))
		if kind == "" {
			kind = "application/octet-stream"
		}
		w.Header().Set("Content-Type", kind)
		_, _ = w.Write(b)
	})
	for path, file := range map[string]string{"/": "index.html"} {
		pattern := "GET " + path
		if path == "/" {
			pattern = "GET /{$}"
		}
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			b, err := webFiles.ReadFile("web/" + file)
			if err != nil {
				http.Error(w, "web asset unavailable", 500)
				return
			}
			switch file {
			case "app.js":
				w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			case "style.css":
				w.Header().Set("Content-Type", "text/css; charset=utf-8")
			default:
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
			}
			_, _ = w.Write(b)
		})
	}
	mux.HandleFunc("GET /ui/config", func(w http.ResponseWriter, r *http.Request) {
		respond(w, map[string]bool{"authentication_required": s.Token != ""}, nil)
	})
}

func (s Server) authorizeHTTP(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; worker-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	deny := func(message string, code int) bool { http.Error(w, message, code); return false }
	if len(s.AllowedHosts) > 0 && !slices.Contains(s.AllowedHosts, strings.ToLower(r.Host)) {
		return deny("unrecognized Host header", http.StatusForbidden)
	}
	public := !s.DisableWeb && (r.Method == "GET" || r.Method == "HEAD") &&
		(r.URL.Path == "/" || publicAsset(r.URL.Path) || r.URL.Path == "/ui/config")
	origin := r.Header.Get("Origin")
	site := r.Header.Get("Sec-Fetch-Site")
	if origin != "" {
		u, err := url.Parse(origin)
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		if err != nil || u.Scheme != scheme || u.Host != r.Host || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return deny("cross-origin requests are disabled", http.StatusForbidden)
		}
	}
	if !public && (origin != "" || site != "") {
		// Allow same-origin native <video>/<audio> streaming when token auth is disabled.
		dest := r.Header.Get("Sec-Fetch-Dest")
		isMediaElement := s.Token == "" && r.Method == "GET" && site == "same-origin" &&
			(dest == "video" || dest == "audio") &&
			strings.HasPrefix(r.URL.Path, "/telemetry/recordings/") &&
			(strings.HasSuffix(r.URL.Path, "/video") || strings.HasSuffix(r.URL.Path, "/audio"))
		if !isMediaElement && (s.DisableWeb || site == "cross-site" || site == "same-site" || site == "none" || r.Header.Get("X-CNCdeck-Client") != "web") {
			return deny("use the same-origin CNCdeck web interface", http.StatusForbidden)
		}
	}
	if !public && s.Token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.Token)) != 1 {
		return deny("API token required", http.StatusUnauthorized)
	}
	return true
}
