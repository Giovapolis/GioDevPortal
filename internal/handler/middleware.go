package handler

import (
	"database/sql"
	"errors"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"golang.org/x/time/rate"

	"giodevportal/internal/domain"
	repo "giodevportal/internal/repository/sqlc"
	"giodevportal/internal/service/auth"
)

func chiURLParam(r *http.Request, name string) string {
	return chi.URLParam(r, name)
}

// SecurityHeaders sets conservative security headers for all responses.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// LimitBody caps request bodies (uploads) before form parsing.
func LimitBody(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (a *App) secureCookies() bool { return a.Cfg.IsProduction() }

func (a *App) setAccessCookie(w http.ResponseWriter, token string) {
	setCookie(w, accessCookie, token, int(a.Auth.AccessTTL().Seconds()), a.secureCookies(), "/")
}

func (a *App) setRefreshCookie(w http.ResponseWriter, token string) {
	setCookie(w, refreshCookie, token, int(a.Auth.RefreshTTL().Seconds()), a.secureCookies(), "/")
}

func (a *App) clearAuthCookies(w http.ResponseWriter) {
	setCookie(w, accessCookie, "", -1, a.secureCookies(), "/")
	setCookie(w, refreshCookie, "", -1, a.secureCookies(), "/")
}

// Authenticate resolves the user from the access token, transparently refreshing it.
func (a *App) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := a.userFromAccessCookie(r)
		if u == nil {
			u = a.userFromRefreshCookie(r, w)
		}
		if u == nil {
			a.clearAuthCookies(w)
			if r.Header.Get("HX-Request") == "true" {
				w.Header().Set("HX-Redirect", "/login")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}

		// A temporary password must be changed before anything else. Without this
		// gate the redirect issued at login is advisory: the account could use the
		// whole portal on a password delivered by email.
		if u.MustChangePassword == 1 && !passwordChangeRoute(r.URL.Path) {
			if r.Header.Get("HX-Request") == "true" {
				w.Header().Set("HX-Redirect", "/change-password")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			http.Redirect(w, r, "/change-password", http.StatusSeeOther)
			return
		}

		next.ServeHTTP(w, r.WithContext(withUser(r.Context(), u)))
	})
}

// passwordChangeRoute lists the only routes reachable with a temporary password.
func passwordChangeRoute(path string) bool {
	return path == "/change-password" || path == "/logout"
}

// errRefreshReused reports that the presented refresh token had already been
// spent by a concurrent request; the transaction rolls back.
var errRefreshReused = errors.New("refresh token already rotated")

// sqlRefreshRevoke spends a refresh token exactly once.
const sqlRefreshRevoke = `UPDATE refresh_tokens SET revoked = 1 WHERE id = ? AND revoked = 0`

// sqlRefreshPrune bounds the table: expired rows older than a month are dropped.
// Recent revoked rows are kept so a replay is recognisable.
const sqlRefreshPrune = `DELETE FROM refresh_tokens WHERE user_id = ? AND expires_at < ?`

func (a *App) userFromAccessCookie(r *http.Request) *repo.User {
	c, err := r.Cookie(accessCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	claims, err := a.Auth.ParseAccessToken(c.Value)
	if err != nil {
		return nil
	}
	u, err := a.Q.GetUserByID(r.Context(), claims.UserID)
	if err != nil || u.IsActive != 1 {
		return nil
	}
	// A password change (or reset) bumps users.updated_at, which retires every
	// access token issued before it instead of waiting up to 15 minutes.
	if claims.IssuedAt != nil {
		if changedAt, ok := domain.ParseTime(u.UpdatedAt); ok && claims.IssuedAt.Before(changedAt) {
			return nil
		}
	}
	return &u
}

// userFromRefreshCookie refreshes the session. The refresh token is single-use:
// it is revoked and replaced, so a stolen token stops working after first use.
func (a *App) userFromRefreshCookie(r *http.Request, w http.ResponseWriter) *repo.User {
	c, err := r.Cookie(refreshCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	row, err := a.Q.GetRefreshTokenByHash(r.Context(), auth.HashToken(c.Value))
	if err != nil || row.Revoked != 0 {
		return nil
	}
	exp, ok := domain.ParseTime(row.ExpiresAt)
	if !ok || !time.Now().Before(exp) {
		return nil
	}
	u, err := a.Q.GetUserByID(r.Context(), row.UserID)
	if err != nil || u.IsActive != 1 {
		return nil
	}

	raw, err := auth.GenerateToken()
	if err != nil {
		return nil
	}
	now := time.Now()
	err = a.withTx(r.Context(), func(tx *sql.Tx, q *repo.Queries) error {
		if _, err := q.CreateRefreshToken(r.Context(), repo.CreateRefreshTokenParams{
			UserID:    u.ID,
			TokenHash: auth.HashToken(raw),
			ExpiresAt: now.Add(a.Auth.RefreshTTL()).UTC().Format(time.RFC3339),
			CreatedAt: domain.Now(),
		}); err != nil {
			return err
		}
		// Only the first request presenting this token may rotate it.
		res, err := tx.ExecContext(r.Context(), sqlRefreshRevoke, row.ID)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return errRefreshReused
		}
		_, _ = tx.ExecContext(r.Context(), sqlRefreshPrune, u.ID, now.Add(-30*24*time.Hour).UTC().Format(time.RFC3339))
		return nil
	})
	if err != nil {
		if !errors.Is(err, errRefreshReused) {
			log.Printf("[auth] rotate refresh user=%d: %v", u.ID, err)
		}
		return nil
	}

	at, err := a.Auth.IssueAccessToken(u.ID, u.Role)
	if err != nil {
		return nil
	}
	a.setAccessCookie(w, at)
	a.setRefreshCookie(w, raw)
	return &u
}

// RequestLog records method, path, status and duration. Only the path is logged:
// query strings carry one-time secrets such as password-reset tokens.
func RequestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		start := time.Now()
		next.ServeHTTP(ww, r)
		log.Printf("[req] %s %s %d %dB %s", r.Method, r.URL.Path, ww.Status(), ww.BytesWritten(), time.Since(start).Round(time.Millisecond))
	})
}

func (a *App) RequireRole(role string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u := userFrom(r.Context())
			if u == nil || u.Role != role {
				if r.Header.Get("HX-Request") == "true" {
					http.Error(w, "No autorizado", http.StatusForbidden)
					return
				}
				http.Error(w, "No autorizado", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CSRF implements a double-submit cookie check and exposes the token to templates.
func (a *App) CSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := ""
		if c, err := r.Cookie(csrfCookie); err == nil {
			token = c.Value
		}
		if token == "" {
			t, err := auth.GenerateToken()
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			token = t
			setCookie(w, csrfCookie, token, 7*24*3600, a.secureCookies(), "/")
		}

		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			sent := r.Header.Get("X-CSRF-Token")
			if sent == "" {
				sent = r.FormValue("csrf_token")
			}
			if sent == "" || sent != token {
				log.Printf("[csrf] rejected %s %s", r.Method, r.URL.Path)
				http.Error(w, "Token CSRF inválido o ausente", http.StatusForbidden)
				return
			}
		}

		next.ServeHTTP(w, r.WithContext(withCSRF(r.Context(), token)))
	})
}

type visitor struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

type ipLimiter struct {
	mu       sync.Mutex
	visitors map[string]*visitor
	limit    rate.Limit
	burst    int
	done     chan struct{}
}

func newIPLimiter(limit rate.Limit, burst int) *ipLimiter {
	l := &ipLimiter{
		visitors: map[string]*visitor{},
		limit:    limit,
		burst:    burst,
		done:     make(chan struct{}),
	}
	go l.cleanup()
	return l
}

func (l *ipLimiter) cleanup() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			l.mu.Lock()
			for ip, v := range l.visitors {
				if time.Since(v.lastSeen) > 10*time.Minute {
					delete(l.visitors, ip)
				}
			}
			l.mu.Unlock()
		case <-l.done:
			return
		}
	}
}

func (l *ipLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	v, ok := l.visitors[key]
	if !ok {
		v = &visitor{limiter: rate.NewLimiter(l.limit, l.burst)}
		l.visitors[key] = v
	}
	v.lastSeen = time.Now()
	return v.limiter.Allow()
}

// newForgotLimiter throttles password-reset emails per address: three per minute
// with a burst of two, so one account cannot be flooded.
func newForgotLimiter() *ipLimiter {
	return newIPLimiter(rate.Limit(3.0/60.0), 2)
}

// RateLimit returns middleware limiting requests per client IP.
func (a *App) RateLimit(perMinute int, burst int) func(http.Handler) http.Handler {
	limiter := newIPLimiter(rate.Limit(float64(perMinute)/60.0), burst)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := r.RemoteAddr
			if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
				ip = host
			}
			if !limiter.allow(ip) {
				w.Header().Set("Retry-After", "30")
				if r.Header.Get("HX-Request") == "true" {
					w.Header().Set("HX-Retarget", "body")
				}
				http.Error(w, "Demasiadas solicitudes. Intenta de nuevo en un momento.", http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
