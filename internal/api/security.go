package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
)

const (
	DefaultHost        = "127.0.0.1"
	DefaultPort        = 7420
	EnvServerToken     = "JOBMATE_SERVER_TOKEN"
	maxJSONRequestSize = 4 * 1024 * 1024
	maxZipUploadBytes  = 64 * 1024 * 1024
	maxDBImportBytes   = 256 * 1024 * 1024
)

type ServerConfig struct {
	Host            string
	Port            int
	AuthToken       string
	AllowedOrigins  []string
	DefaultUserSlug string
	AllowFullAuto   bool
}

// IsLoopbackHost returns true only for explicit loopback addresses so accidental
// wildcard or LAN bindings always trigger token + Origin/CSRF enforcement.
func IsLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.Trim(host, "[]"))
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ValidateServerConfig refuses unauthenticated non-loopback server binds.
func ValidateServerConfig(cfg ServerConfig) error {
	if cfg.Port < 0 || cfg.Port > 65535 {
		return domain.NewError(domain.ErrKindValidationFailed, "api.ValidateServerConfig", fmt.Sprintf("invalid port %d", cfg.Port), domain.ErrValidationFailed)
	}
	host := cfg.Host
	if host == "" {
		host = DefaultHost
	}
	if !IsLoopbackHost(host) && strings.TrimSpace(cfg.AuthToken) == "" {
		return domain.NewError(
			domain.ErrKindAuthRequired,
			"api.ValidateServerConfig",
			fmt.Sprintf("refusing to bind non-loopback host %q without %s set", host, EnvServerToken),
			domain.ErrAuthRequired,
		)
	}
	return nil
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		// SAMEORIGIN permits embedding resume.pdf previews inside the UI.
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		if !(strings.HasPrefix(r.URL.Path, "/api/v1/applications/") && strings.Contains(r.URL.Path, "/files/")) {
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; frame-src 'self' blob:; img-src 'self' blob:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'self'")
		}
		if hasDotDotSegment(r.URL.Path) || hasDotDotSegment(r.URL.RawPath) {
			writeError(w, http.StatusBadRequest, "invalid_path", "path traversal segment rejected")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func hasDotDotSegment(p string) bool {
	if p == "" {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || strings.EqualFold(seg, "%2e%2e") || strings.EqualFold(seg, ".%2e") || strings.EqualFold(seg, "%2e.") {
			return true
		}
	}
	return false
}

func (s *Server) requireAuthAndCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			next.ServeHTTP(w, r)
			return
		}
		if s.cfg.AuthToken != "" {
			if !bearerMatches(r.Header.Get("Authorization"), s.cfg.AuthToken) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="jobmate"`)
				writeError(w, http.StatusUnauthorized, "auth_required", "valid Bearer token required")
				return
			}
		} else if IsLoopbackHost(s.cfg.Host) && !isLoopbackRequestHost(r.Host) {
			// Defeat DNS-rebinding attacks against unauthenticated loopback servers.
			writeError(w, http.StatusForbidden, "invalid_host", "loopback Host header required")
			return
		}
		if isMutatingMethod(r.Method) {
			if !s.isOriginAllowed(r) {
				writeError(w, http.StatusForbidden, "origin_forbidden", "cross-origin mutating request rejected")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func bearerMatches(header, expected string) bool {
	if expected == "" {
		return true
	}
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	got := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	if len(got) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func isLoopbackRequestHost(hostHeader string) bool {
	h := strings.TrimSpace(hostHeader)
	if h == "" {
		return false
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		return IsLoopbackHost(host)
	}
	return IsLoopbackHost(h)
}

func (s *Server) isOriginAllowed(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	for _, allowed := range s.cfg.AllowedOrigins {
		if strings.EqualFold(strings.TrimRight(allowed, "/"), strings.TrimRight(origin, "/")) {
			return true
		}
	}
	return false
}

type apiErrorBody struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		return
	}
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, apiErrorBody{Error: msg, Code: code})
}

func writeDomainError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	var domErr *domain.Error
	if errors.As(err, &domErr) {
		writeError(w, statusForErrorKind(domErr.Kind), string(domErr.Kind), domErr.Error())
		return
	}
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, string(domain.ErrKindNotFound), err.Error())
	case errors.Is(err, domain.ErrValidationFailed):
		writeError(w, http.StatusBadRequest, string(domain.ErrKindValidationFailed), err.Error())
	case errors.Is(err, domain.ErrAuthRequired):
		writeError(w, http.StatusUnauthorized, string(domain.ErrKindAuthRequired), err.Error())
	case errors.Is(err, domain.ErrRateLimited):
		writeError(w, http.StatusTooManyRequests, string(domain.ErrKindRateLimited), err.Error())
	case errors.Is(err, domain.ErrNotImplemented):
		writeError(w, http.StatusNotImplemented, string(domain.ErrKindNotImplemented), err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
	}
}

func statusForErrorKind(kind domain.ErrorKind) int {
	switch kind {
	case domain.ErrKindNotFound:
		return http.StatusNotFound
	case domain.ErrKindValidationFailed:
		return http.StatusBadRequest
	case domain.ErrKindAuthRequired:
		return http.StatusUnauthorized
	case domain.ErrKindRegionRefused, domain.ErrKindAntiBotBlocked:
		return http.StatusForbidden
	case domain.ErrKindRateLimited:
		return http.StatusTooManyRequests
	case domain.ErrKindConflict:
		return http.StatusConflict
	case domain.ErrKindNotImplemented:
		return http.StatusNotImplemented
	case domain.ErrKindTransport:
		return http.StatusBadGateway
	}
	return http.StatusInternalServerError
}
