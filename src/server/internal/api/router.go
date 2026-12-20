package api

import (
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/yamatt/wonky/src/server/internal/enrich"
)

// Router builds the complete HTTP handler: the generated API routes, the
// screenshot media route, and the embedded SPA with history fallback.
func (s *Server) Router(spa fs.FS) http.Handler {
	mux := http.NewServeMux()

	// requireAuth: verifies the session cookie, attaches it to the request and
	// turns away writes that have none.
	requireAuth := s.auth.Middleware(func(w http.ResponseWriter, r *http.Request, reason string) {
		s.fail(w, http.StatusUnauthorized, "unauthorized", reason)
	})

	HandlerWithOptions(s, StdHTTPServerOptions{
		BaseURL:    "",
		BaseRouter: mux,
		Middlewares: []MiddlewareFunc{
			MiddlewareFunc(requireAuth),
		},
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			s.fail(w, http.StatusBadRequest, "invalid request", err.Error())
		},
	})

	// Routed by hand: net/http patterns cannot express a wildcard that is only
	// part of a path segment, which "/media/{id}.webp" needs.
	mux.HandleFunc("GET /media/", s.serveScreenshot)
	mux.HandleFunc("GET /media/icons/", s.serveFavicon)

	// Federation registers on the bare mux, so the inbox does not pass through
	// requireAuth: a remote server proves itself with an HTTP signature over
	// the request, not with a session cookie, and requireAuth turns away every
	// write that has none.
	if s.fediverse != nil {
		s.fediverse.Routes(mux)
	}

	// Everything else is the SPA.
	mux.Handle("/", spaHandler(spa, s.log))

	return s.withCommonHeaders(s.withCORS(mux))
}

// serveFavicon serves a site's cached favicon for /media/icons/{site}.png.
func (s *Server) serveFavicon(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/media/icons/")
	key := strings.TrimSuffix(name, ".png")

	// The key comes from the URL and is about to be joined to a path, so it
	// must be exactly what this service generates and nothing else.
	if key == name || !validSiteKey(key) {
		http.NotFound(w, r)
		return
	}

	f, err := os.Open(enrich.IconPath(s.cfg.MediaDir, key))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	if ct := sniffImageType(f); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		s.internal(w, "reading favicon", err)
		return
	}

	hardenMedia(w)
	// A site's icon changes rarely, and a stale one is a cosmetic problem
	// rather than a correctness one.
	w.Header().Set("Cache-Control", "public, max-age=604800")
	http.ServeContent(w, r, key+".png", info.ModTime(), f)
}

// validSiteKey reports whether a path segment is one of this service's own
// site keys: twelve lower-case hex characters, nothing else.
func validSiteKey(key string) bool {
	if len(key) != 12 {
		return false
	}
	for _, c := range key {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// hardenMedia locks down a cached image response.
//
// These files were downloaded from other people's sites, and they are served
// from this origin. That matters for SVG in particular, which is a document
// format: it can carry script, and the page policy's `script-src 'self'`
// would happily run it, since by then it *is* same-origin. Navigating
// straight to an icon's URL would be enough.
//
// `sandbox` puts the response in a unique opaque origin with scripting
// disabled, which costs nothing for an image and removes the whole class of
// problem — rather than trying to decide which SVGs are safe, which is the
// sanitizing trap again.
func hardenMedia(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

// serveScreenshot serves a cached screenshot for /media/{id}.webp.
func (s *Server) serveScreenshot(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/media/")
	id := strings.TrimSuffix(name, ".webp")

	// The id comes from the URL, so it must look exactly like one before it
	// goes anywhere near the filesystem.
	if id == name || !validID(id) {
		http.NotFound(w, r)
		return
	}

	path := filepath.Join(s.cfg.MediaDir, id+enrich.MediaExt)
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	// The path ends in .webp because the contract says so, but a provider may
	// well have returned PNG or JPEG. Sniff the bytes so the content type
	// describes what is actually being sent; ServeContent would otherwise
	// infer image/webp from the name. If the bytes are not a recognisable
	// image, fall back to the name.
	if ct := sniffImageType(f); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		s.internal(w, "reading screenshot", err)
		return
	}

	hardenMedia(w)
	// Screenshots are immutable for a given bookmark: a new capture replaces
	// the file, and ServeContent revalidates on modification time.
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, id+".webp", info.ModTime(), f)
}

// sniffImageType reports the image media type of r's first bytes, or "" if
// they are not a recognisable image.
func sniffImageType(r io.Reader) string {
	head := make([]byte, 512)
	n, err := io.ReadFull(r, head)
	if n == 0 && err != nil {
		return ""
	}
	if ct := http.DetectContentType(head[:n]); strings.HasPrefix(ct, "image/") {
		return ct
	}
	return ""
}

func validID(id string) bool {
	if len(id) != 12 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// spaHandler serves the embedded Svelte build, falling back to index.html so
// client-side routes survive a reload.
func spaHandler(spa fs.FS, log *slog.Logger) http.Handler {
	files := http.FileServerFS(spa)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if clean == "" {
			clean = "index.html"
		}

		if _, err := fs.Stat(spa, clean); err != nil {
			// Unknown path: hand it to the SPA router.
			index, err := fs.ReadFile(spa, "index.html")
			if err != nil {
				log.Warn("no SPA build is embedded; run the UI build before compiling")
				http.Error(w, "the web interface was not built into this binary", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(index)
			return
		}

		// Vite fingerprints everything under /assets, so it can be cached hard.
		if strings.HasPrefix(clean, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}

// withCORS allows credentialed requests from configured origins, which is what
// the Firefox extension needs for its moz-extension:// origin.
func (s *Server) withCORS(next http.Handler) http.Handler {
	if len(s.cfg.CORSOrigins) == 0 {
		return next
	}
	allowed := make(map[string]bool, len(s.cfg.CORSOrigins))
	for _, o := range s.cfg.CORSOrigins {
		allowed[strings.TrimSuffix(o, "/")] = true
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSuffix(r.Header.Get("Origin"), "/")
		if origin != "" && allowed[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.Header().Add("Vary", "Origin")
		}
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// contentSecurityPolicy is deliberately strict: the interface is a single
// embedded bundle that loads nothing from anywhere else, so everything can be
// denied by default and allowed back one directive at a time.
//
// This is defence in depth, not the guarantee. Text from bookmarked pages
// reaches the interface as plain data — search snippets arrive as runs of
// plain text, and the card builds the <mark> elements itself — so there is no
// escaping step to get wrong. `script-src 'self'` is what would stop an
// injected <script> or an inline onerror= handler if that ever changed, and
// `sandbox` on cached images (see hardenMedia) covers the one kind of file
// this service serves that a browser can treat as a document.
//
//	default-src 'none'  deny everything not named below
//	script-src  'self'  the one bundled module; no inline, no eval
//	style-src   'self'  the one bundled stylesheet; no style="" attributes
//	img-src     'self'  cached screenshots from /media, plus the data: URL
//	            data:   the favicon in index.html is an inline SVG
//	connect-src 'self'  the API is same-origin, by design
//	form-action 'self'  nothing may be posted off-site
//	base-uri    'none'  no <base> rewriting of relative URLs
//	frame-ancestors     nobody may frame this; X-Frame-Options for old browsers
const contentSecurityPolicy = "default-src 'none'; " +
	"script-src 'self'; " +
	"style-src 'self'; " +
	"img-src 'self' data:; " +
	"font-src 'self'; " +
	"connect-src 'self'; " +
	"form-action 'self'; " +
	"base-uri 'none'; " +
	"frame-ancestors 'none'"

// withCommonHeaders applies defensive headers to every response.
func (s *Server) withCommonHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		next.ServeHTTP(w, r)
	})
}
