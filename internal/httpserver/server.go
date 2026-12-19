// Package httpserver is the service's browser-facing HTTP surface: login
// relays to miranda-auth, the session-cookie middleware, the profile and
// document routes (routes.go) and the error mapping.
//
// Identity is the backend's job: userId sent to the card is always the
// miranda-auth-verified username, never anything the browser supplies — a
// signed-in user can only ever see their own profile and documents.
//
// The package depends on narrow interfaces over the upstream clients, so
// tests run the real clients against in-memory fakes of the two contracts.
// Secrets never reach a log line: passwords, cookies, session tokens and
// WebAuthn bodies are not logged at any level.
package httpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/archer-developer/miranda-medical-profile/internal/authclient"
	"github.com/archer-developer/miranda-medical-profile/internal/mcpclient"
	"github.com/archer-developer/miranda-medical-profile/internal/webui"
)

// sessionCookie is host-only by construction (no Domain attribute): on the
// shared parent host Miranda's miranda_session must never be sent here and
// vice versa .
const sessionCookie = "medical_profile_session"

// maxBody bounds every JSON request body; login forms included.
const maxBody = 64 << 10

// AuthClient is the miranda-auth relay surface this package needs.
type AuthClient interface {
	LoginPassword(ctx context.Context, username, password string) (authclient.LoginResult, error)
	WebAuthnBegin(ctx context.Context) (authclient.BeginResult, error)
	WebAuthnFinish(ctx context.Context, challengeID string, credential json.RawMessage) (authclient.LoginResult, error)
	Introspect(ctx context.Context, sessionToken string) (authclient.Session, error)
	Logout(ctx context.Context, sessionToken string) error
	Info(ctx context.Context) (authclient.Info, error)
}

// CardClient is the medical-card MCP surface this package needs.
type CardClient interface {
	Call(ctx context.Context, tool string, args any, out any) error
}

// Server holds the route tree's dependencies.
type Server struct {
	auth    AuthClient
	card    CardClient
	logger  *slog.Logger
	handler http.Handler
}

// New builds the service's HTTP handler.
func New(auth AuthClient, card CardClient, logger *slog.Logger) http.Handler {
	s := &Server{auth: auth, card: card, logger: logger}

	mux := http.NewServeMux()

	// The only unauthenticated health endpoint; leaks nothing beyond
	// liveness — no version strings, no config values.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	// Login routes: no session required.
	mux.HandleFunc("POST /api/auth/password", s.handlePasswordLogin)
	mux.HandleFunc("POST /api/auth/webauthn/begin", s.handleWebAuthnBegin)
	mux.HandleFunc("POST /api/auth/webauthn/finish", s.handleWebAuthnFinish)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)

	// Protected routes.
	mux.HandleFunc("GET /api/session", s.requireSession(s.handleSession))
	s.registerDataRoutes(mux)

	// The PWA shells and static assets (internal/webui). Mounted at "GET /"
	// so every more specific /api and /healthz pattern above wins.
	webHandler, err := webui.New(sessionCookie, auth, logger)
	if err != nil {
		// Template/asset failures are packaging bugs, not runtime states.
		panic("httpserver: webui: " + err.Error())
	}
	mux.Handle("GET /", webHandler)

	s.handler = s.logRequests(mux)
	return s.handler
}

// --- session middleware ---

type ctxKey int

const sessionCtxKey ctxKey = 1

func withSession(ctx context.Context, sess authclient.Session) context.Context {
	return context.WithValue(ctx, sessionCtxKey, sess)
}

func sessionFromCtx(ctx context.Context) (authclient.Session, bool) {
	sess, ok := ctx.Value(sessionCtxKey).(authclient.Session)
	return sess, ok
}

// requireSession guards /api/* data routes: a cookie valid per introspection
// or 401 UNAUTHENTICATED. An unreachable miranda-auth is 502 AUTH_UNAVAILABLE
// and keeps the cookie — an outage must never log anyone out .
func (s *Server) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		if err != nil || cookie.Value == "" {
			writeError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "sign in required")
			return
		}

		sess, err := s.auth.Introspect(r.Context(), cookie.Value)
		if err != nil {
			if errors.Is(err, authclient.ErrUnavailable) {
				writeError(w, http.StatusBadGateway, "AUTH_UNAVAILABLE", "sign-in service is unavailable")
				return
			}
			writeError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "sign in required")
			return
		}
		if !sess.Active {
			clearSessionCookie(w)
			writeError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "sign in required")
			return
		}

		next(w, r.WithContext(withSession(r.Context(), sess)))
	}
}

// --- login relays ---

func (s *Server) handlePasswordLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}

	res, err := s.auth.LoginPassword(r.Context(), in.Username, in.Password)
	if err != nil {
		s.writeAuthError(w, err)
		return
	}

	setSessionCookie(w, res.SessionToken, res.ExpiresAt)
	writeJSON(w, http.StatusOK, map[string]any{"user": res.User})
}

func (s *Server) handleWebAuthnBegin(w http.ResponseWriter, r *http.Request) {
	// The upstream begin takes no body; the ceremony is bound to this
	// client and the origin is read from clientDataJSON at finish (rev 3).
	res, err := s.auth.WebAuthnBegin(r.Context())
	if err != nil {
		s.writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleWebAuthnFinish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ChallengeID string          `json:"challenge_id"`
		Credential  json.RawMessage `json:"credential"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}

	res, err := s.auth.WebAuthnFinish(r.Context(), in.ChallengeID, in.Credential)
	if err != nil {
		if errors.Is(err, authclient.ErrInvalidAssertion) {
			// The credential ID is a public identifier, not key material;
			// logging it on rejection lets an operator spot a stale passkey
			// the device still offers but the auth DB no longer knows.
			var cred struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(in.Credential, &cred)
			s.logger.Warn("webauthn: assertion rejected", "credential_id", cred.ID)
		}
		s.writeAuthError(w, err)
		return
	}

	setSessionCookie(w, res.SessionToken, res.ExpiresAt)
	writeJSON(w, http.StatusOK, map[string]any{"user": res.User})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		// Idempotent: nothing to clear upstream.
		clearSessionCookie(w)
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}

	if err := s.auth.Logout(r.Context(), cookie.Value); err != nil {
		// A logout the backend couldn't complete keeps the cookie (family
		// outage semantics, miranda ADR 001); the client may retry.
		s.writeAuthError(w, err)
		return
	}
	clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{})
}

// writeAuthError maps authclient sentinels to the  statuses.
func (s *Server) writeAuthError(w http.ResponseWriter, err error) {
	var rl *authclient.RateLimitedError
	switch {
	case errors.Is(err, authclient.ErrInvalidCredentials):
		writeError(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "wrong username or password")
	case errors.As(err, &rl):
		if rl.RetryAfter > 0 {
			w.Header().Set("Retry-After", fmt.Sprintf("%d", int(rl.RetryAfter.Seconds())))
		}
		writeError(w, http.StatusTooManyRequests, "RATE_LIMITED", "too many attempts, try again later")
	case errors.Is(err, authclient.ErrInvalidAssertion), errors.Is(err, authclient.ErrInvalidCeremony):
		writeError(w, http.StatusUnauthorized, "PASSKEY_FAILED", "passkey sign-in failed, try again")
	case errors.Is(err, authclient.ErrOriginNotAllowed), errors.Is(err, authclient.ErrBadCredential):
		s.logger.Warn("auth: passkey misconfiguration or broken browser", "error", err)
		writeError(w, http.StatusBadRequest, "PASSKEY_FAILED", "passkey sign-in failed")
	case errors.Is(err, authclient.ErrWebAuthnDisabled):
		writeError(w, http.StatusNotFound, "WEBAUTHN_DISABLED", "passkeys are disabled")
	default:
		writeError(w, http.StatusBadGateway, "AUTH_UNAVAILABLE", "sign-in service is unavailable")
	}
}

// --- /api/session ---

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromCtx(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"user": sess.User})
}

// --- error mapping ---

// writeCardError maps a medical-card call failure to the browser answer.
// USER_NOT_FOUND (the card does not know this auth username) is 403
// NO_ACCESS; FILE_NOT_FOUND is 404 — the card deliberately answers it for a
// missing and a foreign file alike, so existence never leaks.
func writeCardError(w http.ResponseWriter, err error) {
	var cardErr *mcpclient.CardError
	switch {
	case errors.As(err, &cardErr):
		switch cardErr.Code {
		case "USER_NOT_FOUND":
			writeError(w, http.StatusForbidden, "NO_ACCESS", "no access")
		case "FILE_NOT_FOUND":
			writeError(w, http.StatusNotFound, "NOT_FOUND", "file not found")
		default:
			writeError(w, http.StatusUnprocessableEntity, cardErr.Code, cardErr.Message)
		}
	case errors.Is(err, mcpclient.ErrUpstream):
		writeError(w, http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "medical card is unavailable")
	default:
		writeError(w, http.StatusInternalServerError, "INTERNAL", "internal error")
	}
}

// --- cookies ---

func setSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		// No Domain: host-only, so Miranda's cookie on the parent host is
		// never sent here .
	})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

// --- JSON helpers ---

func decodeJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "malformed request body")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeErrorDetails(w, status, code, message, nil)
}

func writeErrorDetails(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	errBody := map[string]any{"code": code, "message": message}
	if details != nil {
		errBody["details"] = details
	}
	writeJSON(w, status, map[string]any{"error": errBody})
}

// --- request logging  ---

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := requestID()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		next.ServeHTTP(rec, r.WithContext(withRequestID(r.Context(), id)))

		attrs := []any{
			"method", r.Method, "path", r.URL.Path,
			"status", rec.status, "duration_ms", time.Since(start).Milliseconds(),
			"request_id", id,
		}
		if sess, ok := sessionFromCtx(r.Context()); ok {
			attrs = append(attrs, "user", sess.User.Username)
		}
		s.logger.Info("http", attrs...)
	})
}

const requestIDCtxKey ctxKey = 2

func withRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDCtxKey, id)
}

// RequestID returns the current request's id for correlating MCP/auth call
// logs (empty outside a request).
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDCtxKey).(string)
	return id
}

func requestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Flush passes streaming flushes through the same wrapper.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
