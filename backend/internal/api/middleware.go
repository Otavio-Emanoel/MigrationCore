package api

import (
	"fmt"
	"net/http"
	"slices"
)

func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")

		origin := r.Header.Get("Origin")
		if origin != "" {
			s.cfgMu.RLock()
			allowedOrigins := s.cfg.Server.CORSAllowedOrigins
			allowed := slices.Contains(allowedOrigins, origin)
			s.cfgMu.RUnlock()

			if allowed {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Last-Event-ID")
				w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition")
			}

			if r.Method == http.MethodOptions {
				if !allowed {
					writeProblem(w, r, s.currentRedactor(), http.StatusForbidden, "CORS_ORIGIN_DENIED",
						"CORS origin not allowed", fmt.Sprintf("Origin %q is not listed in server.cors_allowed_origins", origin))
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}

		defer func() {
			if rec := recover(); rec != nil {
				writeProblem(w, r, s.currentRedactor(), http.StatusInternalServerError, "INTERNAL_ERROR",
					"Internal server error", fmt.Sprintf("unexpected panic: %v", rec))
			}
		}()

		next.ServeHTTP(w, r)
	})
}
