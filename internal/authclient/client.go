// Package authclient relays the terminal's auth operations to miranda-auth
// (spec §3.3). The terminal is client `medical-profile` with key_release:
// false: logins verify credentials only, never unlock keys, and its sessions
// never affect a key's lock state (miranda-auth ADR 001–002).
//
// One Client owns one HTTP client and one introspection cache, mirroring
// miranda's internal/authclient decision (miranda ADR 001): positive
// introspections are cached min(ttl, expires_at), keyed by the token's
// SHA-256 and stored without the token; failures and inactive answers are
// never cached; a generation counter keeps an introspection that raced a
// logout from re-caching the dead token; logout evicts before and after its
// call. Info is cached 60 s.
//
// TLS trust is explicit: only the PEM in CACert is trusted when set (never
// InsecureSkipVerify), the URL must be https, and no proxy is used.
//
// Secrets never reach a log line: passwords, session tokens, the client
// token and WebAuthn bodies are not logged at any level; only endpoint,
// username (password login), result code and duration are.
package authclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"
)

// callTimeout bounds every auth call; an unreachable miranda-auth must
// surface as 502 AUTH_UNAVAILABLE at the HTTP layer, not hang the request.
const callTimeout = 10 * time.Second

// infoTTL is the fixed Info cache lifetime (spec §3.3, miranda C-4 parity).
const infoTTL = 60 * time.Second

// Config carries what New needs from internal/config plus the resolved
// client token (the config stores only the env var's name).
type Config struct {
	URL      string
	Token    string
	CACert   string // PEM file path; empty means system roots
	CacheTTL time.Duration
}

// User is the identity miranda-auth verified.
type User struct {
	Username string `json:"username"`
	FullName string `json:"full_name"`
}

// LoginResult is a successful password or passkey login. KeyBearing is
// always false for this verify-only client; it is decoded for contract
// fidelity, never acted on.
type LoginResult struct {
	SessionToken string    `json:"session_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	KeyBearing   bool      `json:"key_bearing"`
	User         User      `json:"user"`
}

// Session is an introspection answer. Active false covers every inactive
// case (unknown, expired, logged-out, other client) — the upstream never
// distinguishes them.
type Session struct {
	Active    bool      `json:"active"`
	User      User      `json:"user"`
	ExpiresAt time.Time `json:"expires_at"`
}

// BeginResult is a discoverable-login ceremony. PublicKeyOptions is the
// browser's navigator.credentials.get() argument, relayed unchanged.
type BeginResult struct {
	ChallengeID      string          `json:"challenge_id"`
	PublicKeyOptions json.RawMessage `json:"public_key_options"`
}

// Info is GET /v1/info.
type Info struct {
	WebAuthnEnabled bool `json:"webauthn_enabled"`
}

// Sentinel errors, one per contract code the terminal distinguishes. The
// HTTP layer maps them to the spec §3.2 statuses; everything else is
// ErrUnavailable (transport failure, non-contract body, unknown code, or a
// misconfiguration code — a wrong client token must never read as a wrong
// password).
var (
	ErrInvalidCredentials = errors.New("authclient: invalid credentials")
	ErrInvalidSession     = errors.New("authclient: invalid session")
	ErrInvalidAssertion   = errors.New("authclient: invalid assertion")
	ErrInvalidCeremony    = errors.New("authclient: invalid ceremony")
	ErrOriginNotAllowed   = errors.New("authclient: origin not allowed")
	ErrBadCredential      = errors.New("authclient: bad credential")
	ErrWebAuthnDisabled   = errors.New("authclient: webauthn disabled")
	ErrUnavailable        = errors.New("authclient: auth service unavailable")
)

// RateLimitedError carries the upstream Retry-After so the login page can
// say "try again in N min" (spec S-72).
type RateLimitedError struct {
	RetryAfter time.Duration
}

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("authclient: rate limited, retry after %s", e.RetryAfter)
}

// Client is the single miranda-auth relay. Safe for concurrent use.
type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
	cacheTTL   time.Duration
	logger     *slog.Logger

	mu        sync.Mutex
	gen       uint64 // bumped on every eviction; guards in-flight introspections
	cache     map[string]cacheEntry
	infoCache *infoEntry
}

type cacheEntry struct {
	session   Session
	expiresAt time.Time // cache lifetime end: min(now+ttl, session.ExpiresAt)
}

type infoEntry struct {
	info      Info
	expiresAt time.Time
}

// New builds the client. It rejects a non-https URL and an unreadable or
// invalid CA PEM at construction, so a misconfiguration is fatal at startup
// rather than at the first login.
func New(cfg Config, logger *slog.Logger) (*Client, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("authclient: url must be an absolute https URL, got %q", cfg.URL)
	}
	if cfg.Token == "" {
		return nil, fmt.Errorf("authclient: client token must not be empty")
	}
	if cfg.CacheTTL <= 0 {
		return nil, fmt.Errorf("authclient: cache ttl must be positive")
	}

	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CACert != "" {
		pem, err := os.ReadFile(cfg.CACert)
		if err != nil {
			return nil, fmt.Errorf("authclient: read ca_cert %s: %w", cfg.CACert, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("authclient: ca_cert %s contains no valid PEM certificate", cfg.CACert)
		}
		// Trust only the pinned CA, never the system roots alongside it.
		tlsCfg.RootCAs = pool
	}

	return &Client{
		baseURL:  cfg.URL,
		token:    cfg.Token,
		cacheTTL: cfg.CacheTTL,
		logger:   logger,
		httpClient: &http.Client{
			Timeout: callTimeout,
			Transport: &http.Transport{
				TLSClientConfig: tlsCfg,
				Proxy:           nil, // no proxy: the pinned trust must not be bypassed
			},
		},
		cache: make(map[string]cacheEntry),
	}, nil
}

// LoginPassword relays POST /v1/login/password. For this verify-only client
// the upstream checks bcrypt and creates a session; no keyring is touched.
func (c *Client) LoginPassword(ctx context.Context, username, password string) (LoginResult, error) {
	var out LoginResult
	err := c.do(ctx, http.MethodPost, "/v1/login/password",
		struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}{username, password}, &out, "user", username)
	if err != nil {
		return LoginResult{}, err
	}
	c.prime(out)
	return out, nil
}

// WebAuthnBegin relays POST /v1/webauthn/login/begin, which takes no body.
// The ceremony is bound to this client by the upstream; the origin is read
// from the browser's clientDataJSON at finish (spec rev 3).
func (c *Client) WebAuthnBegin(ctx context.Context) (BeginResult, error) {
	var out BeginResult
	err := c.do(ctx, http.MethodPost, "/v1/webauthn/login/begin", nil, &out)
	if err != nil {
		return BeginResult{}, err
	}
	return out, nil
}

// WebAuthnFinish relays {challenge_id, credential} unchanged. The PWA never
// requests the PRF extension; if a browser sends PRF results anyway the
// upstream ignores them for this client.
func (c *Client) WebAuthnFinish(ctx context.Context, challengeID string, credential json.RawMessage) (LoginResult, error) {
	var out LoginResult
	err := c.do(ctx, http.MethodPost, "/v1/webauthn/login/finish",
		struct {
			ChallengeID string          `json:"challenge_id"`
			Credential  json.RawMessage `json:"credential"`
		}{challengeID, credential}, &out)
	if err != nil {
		return LoginResult{}, err
	}
	c.prime(out)
	return out, nil
}

// Introspect returns the session for a token, cached ≤ CacheTTL. An
// inactive answer is returned as Session{Active: false} and never cached.
func (c *Client) Introspect(ctx context.Context, sessionToken string) (Session, error) {
	key := tokenKey(sessionToken)

	c.mu.Lock()
	if entry, ok := c.cache[key]; ok && time.Now().Before(entry.expiresAt) {
		c.mu.Unlock()
		return entry.session, nil
	}
	gen := c.gen
	c.mu.Unlock()

	var out Session
	err := c.do(ctx, http.MethodPost, "/v1/sessions/introspect",
		struct {
			SessionToken string `json:"session_token"`
		}{sessionToken}, &out)
	if err != nil {
		return Session{}, err
	}
	if !out.Active {
		return out, nil
	}

	c.mu.Lock()
	// A logout that raced this call bumped gen; caching now would resurrect
	// the dead token for up to the TTL.
	if c.gen == gen {
		c.cache[key] = cacheEntry{session: out, expiresAt: cacheExpiry(time.Now(), c.cacheTTL, out.ExpiresAt)}
	}
	c.mu.Unlock()
	return out, nil
}

// Logout evicts the cache entry before and after the upstream call and
// bumps the generation both times, so an introspection in flight across the
// logout can neither serve nor re-cache the dead token (miranda B-19/C-1).
func (c *Client) Logout(ctx context.Context, sessionToken string) error {
	key := tokenKey(sessionToken)

	c.mu.Lock()
	delete(c.cache, key)
	c.gen++
	c.mu.Unlock()

	err := c.do(ctx, http.MethodPost, "/v1/logout",
		struct {
			SessionToken string `json:"session_token"`
		}{sessionToken}, nil)

	c.mu.Lock()
	delete(c.cache, key)
	c.gen++
	c.mu.Unlock()

	return err
}

// Info returns GET /v1/info, cached 60 s; failures are never cached.
func (c *Client) Info(ctx context.Context) (Info, error) {
	c.mu.Lock()
	if c.infoCache != nil && time.Now().Before(c.infoCache.expiresAt) {
		info := c.infoCache.info
		c.mu.Unlock()
		return info, nil
	}
	c.mu.Unlock()

	var out Info
	if err := c.do(ctx, http.MethodGet, "/v1/info", nil, &out); err != nil {
		return Info{}, err
	}

	c.mu.Lock()
	c.infoCache = &infoEntry{info: out, expiresAt: time.Now().Add(infoTTL)}
	c.mu.Unlock()
	return out, nil
}

// prime caches a fresh login's session so the first introspection after
// Set-Cookie is a cache hit.
func (c *Client) prime(result LoginResult) {
	c.mu.Lock()
	c.cache[tokenKey(result.SessionToken)] = cacheEntry{
		session:   Session{Active: true, User: result.User, ExpiresAt: result.ExpiresAt},
		expiresAt: cacheExpiry(time.Now(), c.cacheTTL, result.ExpiresAt),
	}
	c.mu.Unlock()
}

func cacheExpiry(now time.Time, ttl time.Duration, sessionExpiry time.Time) time.Time {
	expiry := now.Add(ttl)
	if sessionExpiry.Before(expiry) {
		return sessionExpiry
	}
	return expiry
}

// tokenKey hashes the session token so neither the cache nor any log line
// ever holds the raw token.
func tokenKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// do performs one contract call: JSON in, strict JSON out, the error
// envelope mapped to sentinels. It logs endpoint, result and duration —
// never bodies, tokens or passwords.
func (c *Client) do(ctx context.Context, method, path string, body any, out any, logAttrs ...any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	var reqBody io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("authclient: marshal %s request: %w", path, err)
		}
		reqBody = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reqBody)
	if err != nil {
		return fmt.Errorf("authclient: build %s request: %w", path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	start := time.Now()
	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.logger.Warn("auth: call failed", append([]any{"endpoint", path, "error", err, "duration_ms", time.Since(start).Milliseconds()}, logAttrs...)...)
		return fmt.Errorf("%w: %s: %v", ErrUnavailable, path, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("%w: %s: read response: %v", ErrUnavailable, path, err)
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out != nil {
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.DisallowUnknownFields()
			if err := dec.Decode(out); err != nil {
				return fmt.Errorf("%w: %s: non-contract response: %v", ErrUnavailable, path, err)
			}
		}
		c.logger.Info("auth: call", append([]any{"endpoint", path, "status", resp.StatusCode, "duration_ms", time.Since(start).Milliseconds()}, logAttrs...)...)
		return nil
	}

	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Error.Code == "" {
		return fmt.Errorf("%w: %s: status %d, non-contract error body", ErrUnavailable, path, resp.StatusCode)
	}
	code := envelope.Error.Code

	attrs := append([]any{"endpoint", path, "status", resp.StatusCode, "code", code, "duration_ms", time.Since(start).Milliseconds()}, logAttrs...)
	switch code {
	case "INVALID_CREDENTIALS", "INVALID_SESSION", "INVALID_ASSERTION", "INVALID_CEREMONY", "ORIGIN_NOT_ALLOWED", "BAD_CREDENTIAL", "WEBAUTHN_DISABLED", "RATE_LIMITED":
		c.logger.Info("auth: call", attrs...)
	default:
		// Misconfiguration (wrong client token, forbidden client) or an
		// upstream bug: loud, and never surfaced as a credential problem.
		c.logger.Error("auth: call", attrs...)
	}

	switch code {
	case "INVALID_CREDENTIALS":
		return ErrInvalidCredentials
	case "INVALID_SESSION":
		return ErrInvalidSession
	case "INVALID_ASSERTION":
		return ErrInvalidAssertion
	case "INVALID_CEREMONY":
		return ErrInvalidCeremony
	case "ORIGIN_NOT_ALLOWED":
		return ErrOriginNotAllowed
	case "BAD_CREDENTIAL":
		return ErrBadCredential
	case "WEBAUTHN_DISABLED":
		return ErrWebAuthnDisabled
	case "RATE_LIMITED":
		return &RateLimitedError{RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
	default:
		return fmt.Errorf("%w: %s: %s", ErrUnavailable, path, code)
	}
}

// retryAfter parses the header's seconds; a missing or malformed value
// yields 0 (the login page then shows a generic "try later").
func retryAfter(header string) time.Duration {
	secs, err := strconv.Atoi(header)
	if err != nil || secs < 0 {
		return 0
	}
	return time.Duration(secs) * time.Second
}
