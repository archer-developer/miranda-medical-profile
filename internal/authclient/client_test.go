package authclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testClientToken = "client-token-secret"

// fakeAuth is an in-memory fake of the miranda-auth contract subset the
// terminal uses (spec §3.3). It counts calls so cache behaviour is
// observable, and can block an introspection mid-flight to test the
// logout race.
type fakeAuth struct {
	mu             sync.Mutex
	introspectCall int
	logoutCalls    int
	infoCalls      int
	loggedOut      map[string]bool
	lastCredential json.RawMessage
	webauthnOff    bool

	blockCh    chan struct{} // when set, introspection waits on it
	receivedCh chan struct{} // closed when a blocked introspection arrives
}

func newFakeAuth() *fakeAuth {
	return &fakeAuth{loggedOut: make(map[string]bool)}
}

func (f *fakeAuth) handler() http.Handler {
	mux := http.NewServeMux()

	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	writeErr := func(w http.ResponseWriter, status int, code string) {
		writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": code}})
	}
	authorized := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+testClientToken {
			writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED_CLIENT")
			return false
		}
		return true
	}
	loginAnswer := func(username string) LoginResult {
		return LoginResult{
			SessionToken: "tok-" + username,
			ExpiresAt:    time.Now().Add(time.Hour).UTC().Truncate(time.Second),
			User:         User{Username: username, FullName: "Full " + username},
		}
	}

	mux.HandleFunc("POST /v1/login/password", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		var in struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, "BAD_REQUEST")
			return
		}
		switch {
		case in.Username == "limited":
			w.Header().Set("Retry-After", "120")
			writeErr(w, http.StatusTooManyRequests, "RATE_LIMITED")
		case in.Password == "good" || in.Password == "supersecret-password":
			writeJSON(w, http.StatusOK, loginAnswer(in.Username))
		default:
			writeErr(w, http.StatusUnauthorized, "INVALID_CREDENTIALS")
		}
	})

	mux.HandleFunc("POST /v1/webauthn/login/begin", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		f.mu.Lock()
		off := f.webauthnOff
		f.mu.Unlock()
		if off {
			writeErr(w, http.StatusNotFound, "WEBAUTHN_DISABLED")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"challenge_id":       "ch1",
			"public_key_options": map[string]any{"challenge": "abc"},
		})
	})

	mux.HandleFunc("POST /v1/webauthn/login/finish", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		var in struct {
			ChallengeID string          `json:"challenge_id"`
			Credential  json.RawMessage `json:"credential"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, "BAD_REQUEST")
			return
		}
		f.mu.Lock()
		f.lastCredential = in.Credential
		f.mu.Unlock()
		if in.ChallengeID != "ch1" {
			writeErr(w, http.StatusUnauthorized, "INVALID_CEREMONY")
			return
		}
		writeJSON(w, http.StatusOK, loginAnswer("webauthn"))
	})

	mux.HandleFunc("POST /v1/sessions/introspect", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		var in struct {
			SessionToken string `json:"session_token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, "BAD_REQUEST")
			return
		}

		f.mu.Lock()
		f.introspectCall++
		active := !f.loggedOut[in.SessionToken] && in.SessionToken != "unknown"
		block := f.blockCh
		received := f.receivedCh
		// One-shot: only the first introspection blocks; later ones must
		// neither wait nor close the signalling channels again.
		f.blockCh = nil
		f.receivedCh = nil
		f.mu.Unlock()

		// The answer is decided before the block: a real upstream may have
		// processed the introspection before the logout arrived.
		if block != nil {
			if received != nil {
				close(received)
			}
			<-block
		}

		if !active {
			writeJSON(w, http.StatusOK, map[string]any{"active": false})
			return
		}
		expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
		if in.SessionToken == "tok-short" {
			expires = time.Now().Add(80 * time.Millisecond)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"active":     true,
			"user":       User{Username: "alice", FullName: "Full alice"},
			"expires_at": expires,
		})
	})

	mux.HandleFunc("POST /v1/logout", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		var in struct {
			SessionToken string `json:"session_token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, "BAD_REQUEST")
			return
		}
		f.mu.Lock()
		f.logoutCalls++
		f.loggedOut[in.SessionToken] = true
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{})
	})

	mux.HandleFunc("GET /v1/info", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		f.mu.Lock()
		f.infoCalls++
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, Info{WebAuthnEnabled: true})
	})

	return mux
}

func (f *fakeAuth) counters() (introspect, logout, info int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.introspectCall, f.logoutCalls, f.infoCalls
}

// startFake runs the fake over TLS and returns a client pinned to the
// server's certificate — the same trust path production uses.
func startFake(t *testing.T, f *fakeAuth, logger *slog.Logger) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewTLSServer(f.handler())
	t.Cleanup(srv.Close)

	caPath := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: srv.Certificate().Raw,
	}), 0o644))

	c, err := New(Config{URL: srv.URL, Token: testClientToken, CACert: caPath, CacheTTL: time.Minute}, logger)
	require.NoError(t, err)
	return c, srv
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
}

func TestPasswordLogin_SuccessAndPrimesCache(t *testing.T) {
	f := newFakeAuth()
	c, _ := startFake(t, f, discardLogger())

	res, err := c.LoginPassword(context.Background(), "alice", "good")
	require.NoError(t, err)
	assert.Equal(t, "tok-alice", res.SessionToken)
	assert.Equal(t, "alice", res.User.Username)
	assert.Equal(t, "Full alice", res.User.FullName)
	assert.False(t, res.KeyBearing, "verify-only client never bears keys")

	// The login primed the cache: introspection must not hit the network.
	sess, err := c.Introspect(context.Background(), res.SessionToken)
	require.NoError(t, err)
	assert.True(t, sess.Active)
	introspect, _, _ := f.counters()
	assert.Equal(t, 0, introspect)
}

func TestPasswordLogin_InvalidCredentials(t *testing.T) {
	c, _ := startFake(t, newFakeAuth(), discardLogger())

	_, err := c.LoginPassword(context.Background(), "alice", "wrong")
	assert.ErrorIs(t, err, ErrInvalidCredentials)
}

func TestPasswordLogin_RateLimitedCarriesRetryAfter(t *testing.T) {
	c, _ := startFake(t, newFakeAuth(), discardLogger())

	_, err := c.LoginPassword(context.Background(), "limited", "good")
	var rl *RateLimitedError
	require.ErrorAs(t, err, &rl)
	assert.Equal(t, 120*time.Second, rl.RetryAfter)
}

func TestWebAuthnBeginFinish_RelaysCredentialUnchanged(t *testing.T) {
	f := newFakeAuth()
	c, _ := startFake(t, f, discardLogger())

	begin, err := c.WebAuthnBegin(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "ch1", begin.ChallengeID)
	assert.NotEmpty(t, begin.PublicKeyOptions)

	credential := json.RawMessage(`{"id":"cred1","response":{"clientDataJSON":"eyJ0eXBlIjoid2ViYXV0aG4uZ2V0In0="}}`)
	res, err := c.WebAuthnFinish(context.Background(), begin.ChallengeID, credential)
	require.NoError(t, err)
	assert.Equal(t, "tok-webauthn", res.SessionToken)

	f.mu.Lock()
	assert.JSONEq(t, string(credential), string(f.lastCredential))
	f.mu.Unlock()
}

func TestWebAuthnFinish_InvalidCeremony(t *testing.T) {
	c, _ := startFake(t, newFakeAuth(), discardLogger())

	_, err := c.WebAuthnFinish(context.Background(), "stale", json.RawMessage(`{}`))
	assert.ErrorIs(t, err, ErrInvalidCeremony)
}

func TestWebAuthnBegin_Disabled(t *testing.T) {
	f := newFakeAuth()
	f.webauthnOff = true
	c, _ := startFake(t, f, discardLogger())

	_, err := c.WebAuthnBegin(context.Background())
	assert.ErrorIs(t, err, ErrWebAuthnDisabled)
}

func TestIntrospect_CachesPositiveAnswers(t *testing.T) {
	f := newFakeAuth()
	c, _ := startFake(t, f, discardLogger())

	for range 2 {
		sess, err := c.Introspect(context.Background(), "tok-active")
		require.NoError(t, err)
		assert.True(t, sess.Active)
	}
	introspect, _, _ := f.counters()
	assert.Equal(t, 1, introspect)
}

func TestIntrospect_InactiveNeverCached(t *testing.T) {
	f := newFakeAuth()
	c, _ := startFake(t, f, discardLogger())

	for range 2 {
		sess, err := c.Introspect(context.Background(), "unknown")
		require.NoError(t, err)
		assert.False(t, sess.Active)
	}
	introspect, _, _ := f.counters()
	assert.Equal(t, 2, introspect)
}

func TestIntrospect_CacheLifetimeEndsWithSession(t *testing.T) {
	f := newFakeAuth()
	c, _ := startFake(t, f, discardLogger())

	_, err := c.Introspect(context.Background(), "tok-short") // expires in 80ms
	require.NoError(t, err)
	time.Sleep(120 * time.Millisecond)
	_, err = c.Introspect(context.Background(), "tok-short")
	require.NoError(t, err)

	introspect, _, _ := f.counters()
	assert.Equal(t, 2, introspect, "cache must not outlive the session")
}

func TestLogout_EvictsCacheAndCallsUpstream(t *testing.T) {
	f := newFakeAuth()
	c, _ := startFake(t, f, discardLogger())

	_, err := c.Introspect(context.Background(), "tok-active")
	require.NoError(t, err)
	require.NoError(t, c.Logout(context.Background(), "tok-active"))

	sess, err := c.Introspect(context.Background(), "tok-active")
	require.NoError(t, err)
	assert.False(t, sess.Active, "the dead token must not be served from cache")

	introspect, logout, _ := f.counters()
	assert.Equal(t, 2, introspect)
	assert.Equal(t, 1, logout)
}

func TestLogout_RacingIntrospection_DoesNotRecache(t *testing.T) {
	f := newFakeAuth()
	f.blockCh = make(chan struct{})
	f.receivedCh = make(chan struct{})
	// Capture the channels: the handler nils the fields after taking them
	// (one-shot), so reading the fields here would receive from nil.
	block, received := f.blockCh, f.receivedCh
	c, _ := startFake(t, f, discardLogger())

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		// The upstream answers active (decided before the logout), but the
		// answer arrives after Logout bumped the generation.
		_, err := c.Introspect(context.Background(), "tok-active")
		assert.NoError(t, err)
	}()

	<-received
	require.NoError(t, c.Logout(context.Background(), "tok-active"))
	close(block)
	wg.Wait()

	// The racing answer must not have been cached: this hits the network.
	sess, err := c.Introspect(context.Background(), "tok-active")
	require.NoError(t, err)
	assert.False(t, sess.Active)
	introspect, _, _ := f.counters()
	assert.Equal(t, 2, introspect)
}

func TestInfo_Cached(t *testing.T) {
	f := newFakeAuth()
	c, _ := startFake(t, f, discardLogger())

	for range 2 {
		info, err := c.Info(context.Background())
		require.NoError(t, err)
		assert.True(t, info.WebAuthnEnabled)
	}
	_, _, info := f.counters()
	assert.Equal(t, 1, info)
}

func TestWrongClientToken_IsUnavailableNotCredentials(t *testing.T) {
	f := newFakeAuth()
	srv := httptest.NewTLSServer(f.handler())
	t.Cleanup(srv.Close)
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: srv.Certificate().Raw,
	}), 0o644))
	c, err := New(Config{URL: srv.URL, Token: "wrong-token", CACert: caPath, CacheTTL: time.Minute}, discardLogger())
	require.NoError(t, err)

	_, err = c.LoginPassword(context.Background(), "alice", "good")
	assert.ErrorIs(t, err, ErrUnavailable, "a wrong client token must never read as a wrong password")
	assert.NotErrorIs(t, err, ErrInvalidCredentials)
}

func TestTLS_WrongCA_Fails(t *testing.T) {
	f := newFakeAuth()
	srv := httptest.NewTLSServer(f.handler())
	t.Cleanup(srv.Close)

	// httptest's built-in certificate is the same for every server, so a
	// genuinely unrelated self-signed certificate is generated here —
	// pinning it must fail the handshake with the real server.
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caPath, unrelatedCertPEM(t), 0o644))
	c, err := New(Config{URL: srv.URL, Token: testClientToken, CACert: caPath, CacheTTL: time.Minute}, discardLogger())
	require.NoError(t, err)

	_, err = c.LoginPassword(context.Background(), "alice", "good")
	assert.ErrorIs(t, err, ErrUnavailable)
}

// unrelatedCertPEM generates a fresh self-signed certificate that no
// httptest server trusts or serves.
func unrelatedCertPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "unrelated"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestNew_RejectsBadConfig(t *testing.T) {
	logger := discardLogger()

	_, err := New(Config{URL: "http://127.0.0.1:8795", Token: "t", CacheTTL: time.Minute}, logger)
	assert.ErrorContains(t, err, "https")

	_, err = New(Config{URL: "https://127.0.0.1:8795", Token: "", CacheTTL: time.Minute}, logger)
	assert.ErrorContains(t, err, "token")

	_, err = New(Config{URL: "https://127.0.0.1:8795", Token: "t", CacheTTL: 0}, logger)
	assert.ErrorContains(t, err, "ttl")

	_, err = New(Config{URL: "https://127.0.0.1:8795", Token: "t", CacheTTL: time.Minute, CACert: "/nonexistent.pem"}, logger)
	assert.ErrorContains(t, err, "ca_cert")
}

func TestTransportFailure_IsUnavailable(t *testing.T) {
	f := newFakeAuth()
	c, srv := startFake(t, f, discardLogger())
	srv.Close()

	_, err := c.LoginPassword(context.Background(), "alice", "good")
	assert.ErrorIs(t, err, ErrUnavailable)
}

func TestNoSecretsInLogs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, _ := startFake(t, newFakeAuth(), logger)

	res, err := c.LoginPassword(context.Background(), "alice", "supersecret-password")
	require.NoError(t, err)
	_, err = c.WebAuthnFinish(context.Background(), "ch1", json.RawMessage(`{"id":"secret-credential-body"}`))
	require.NoError(t, err)
	_, err = c.Introspect(context.Background(), res.SessionToken)
	require.NoError(t, err)
	require.NoError(t, c.Logout(context.Background(), res.SessionToken))

	logs := buf.String()
	assert.NotContains(t, logs, "supersecret-password")
	assert.NotContains(t, logs, testClientToken)
	assert.NotContains(t, logs, res.SessionToken)
	assert.NotContains(t, logs, "secret-credential-body")
}

func TestErrorSentinelsAreDistinct(t *testing.T) {
	// The HTTP layer maps each sentinel to its own status; a collapse here
	// would silently merge 401/400/404 answers.
	all := []error{ErrInvalidCredentials, ErrInvalidSession, ErrInvalidAssertion, ErrInvalidCeremony, ErrOriginNotAllowed, ErrBadCredential, ErrWebAuthnDisabled, ErrUnavailable}
	for i, a := range all {
		for j, b := range all {
			if i != j {
				assert.False(t, errors.Is(a, b), "%v must not match %v", a, b)
			}
		}
	}
}
