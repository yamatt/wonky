package auth

import (
	"context"
	"net/http"
	"strings"
)

type contextKey struct{}

// WithSession attaches a verified session to a request context.
func WithSession(ctx context.Context, s *Session) context.Context {
	return context.WithValue(ctx, contextKey{}, s)
}

// FromContext returns the session attached by RequireAuth, if any.
func FromContext(ctx context.Context) *Session {
	s, _ := ctx.Value(contextKey{}).(*Session)
	return s
}

// Middleware verifies the session cookie on write requests and rejects the
// request with deny when it is missing, expired or not permitted to write.
//
// Reads are deliberately left open: bookmarks are meant to be shared, and the
// feed and future ActivityPub endpoints are public by design.
func (a *Authenticator) Middleware(deny func(w http.ResponseWriter, r *http.Request, reason string)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s, err := a.SessionFrom(r); err == nil {
				r = r.WithContext(WithSession(r.Context(), s))
			}

			// The /auth routes manage sessions themselves: signing out without
			// a session is a no-op, not an error.
			if strings.HasPrefix(r.URL.Path, "/auth/") {
				next.ServeHTTP(w, r)
				return
			}

			if isWrite(r.Method) {
				s := FromContext(r.Context())
				switch {
				case !a.Enabled():
					deny(w, r, "this instance has no identity provider configured, so it is read-only")
					return
				case !s.Valid():
					deny(w, r, "sign in to change bookmarks")
					return
				case !a.cfg.CanWrite(s.Sub):
					deny(w, r, "this user may not change bookmarks on this instance")
					return
				}
			}

			next.ServeHTTP(w, r)
		})
	}
}

func isWrite(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}
