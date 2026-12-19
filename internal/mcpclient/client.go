// Package mcpclient is this service's MCP client for miranda-medical-card
// (spec §3.4): official go-sdk StreamableClientTransport, this service's own
// bearer token, pinned TLS, a per-call timeout, and the §3.4 tool allowlist
// enforced client-side before any network call (S-22) — the card enforces
// the same list server-side through the token's allowed_tools.
//
// Reconnect on session loss is lazy and never replays a failed call: a
// transport failure marks the session dead so the NEXT call reconnects, but
// the failed call itself is returned as an error. Replaying a write could
// double-log an entry; the spec's conflict handling (§5.5) belongs to the
// UI, not to this layer.
//
// Tool errors (the card's {"code","message"} text on IsError) become
// *CardError so the HTTP layer can map USER_NOT_FOUND → 403 NO_ACCESS and
// INVALID_* → 409/422 (spec §3.2). Transport failures and timeouts become
// ErrUpstream → 502 UPSTREAM_UNAVAILABLE.
package mcpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const clientVersion = "0.1.0"

// allowedTools is the whole surface this service may call: the profile
// snapshot, the document list (it carries each fileId), the access-checked
// file download, and medical.ask — used only for the short "what does this lab
// parameter mean for me" explanation. The LLM runs inside the card; this
// service still embeds none. No write tool, no upload — the card enforces the
// same list server-side through the token's allowed_tools.
var allowedTools = map[string]struct{}{
	"medical.profile":        {},
	"medical.list_documents": {},
	"medical.download_file":  {},
	"medical.ask":            {},
}

// downloadTimeout bounds medical.download_file: the file travels base64-
// encoded inside one MCP result (up to the card's files.max_size_bytes), far
// slower than the metadata tools the plain per-call timeout is sized for.
const downloadTimeout = 90 * time.Second

// askTimeout bounds medical.ask: an agent loop that calls card tools several
// times between model turns, far slower than the metadata tools.
const askTimeout = 120 * time.Second

// ErrToolNotAllowed is returned before any network call for a tool outside
// the allowlist — a compromised frontend must not reach LLM or document
// tools even if the card's server-side list were misconfigured.
var ErrToolNotAllowed = errors.New("mcpclient: tool not allowed for this service")

// ErrUpstream means the card is unreachable, timed out, or the session died
// — the HTTP layer answers 502 UPSTREAM_UNAVAILABLE.
var ErrUpstream = errors.New("mcpclient: medical card unavailable")

// CardError is a tool-level error the card reported (IsError with a
// {"code","message"} text), e.g. USER_NOT_FOUND, INVALID_FEEDING,
// FORBIDDEN_TOOL. The session is alive; the call simply failed.
type CardError struct {
	Code    string
	Message string
}

func (e *CardError) Error() string {
	return fmt.Sprintf("mcpclient: card error %s: %s", e.Code, e.Message)
}

// Config carries what New needs from internal/config plus the resolved
// terminal token (the config stores only the env var's name).
type Config struct {
	URL     string
	Token   string
	CACert  string // PEM file path; empty means system roots
	Timeout time.Duration
}

// Client is safe for concurrent use; one MCP session is shared and
// re-established lazily after a transport failure.
type Client struct {
	url        string
	token      string
	timeout    time.Duration
	httpClient *http.Client
	logger     *slog.Logger

	mu      sync.Mutex
	session *mcp.ClientSession
}

// New validates the configuration and builds the pinned-TLS HTTP client.
// The MCP session itself is opened lazily on the first call, so the service
// starts even while the card is down (reads then answer 502, not a crash).
func New(cfg Config, logger *slog.Logger) (*Client, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("mcpclient: url must be an absolute https URL, got %q", cfg.URL)
	}
	if cfg.Token == "" {
		return nil, fmt.Errorf("mcpclient: token must not be empty")
	}
	if cfg.Timeout <= 0 {
		return nil, fmt.Errorf("mcpclient: timeout must be positive")
	}

	httpClient, err := HTTPClient(cfg.Token, cfg.CACert)
	if err != nil {
		return nil, err
	}

	return &Client{
		url:        cfg.URL,
		token:      cfg.Token,
		timeout:    cfg.Timeout,
		logger:     logger,
		httpClient: httpClient,
	}, nil
}

// HTTPClient builds the pinned-TLS bearer client every connection to the
// card uses — the MCP session here and the cardstream SSE subscription.
// The trust setup lives in one place so the two can't drift. No client
// timeout: the SSE stream is long-lived; per-call timeouts are applied by
// the caller (Client.Call).
func HTTPClient(token, caCert string) (*http.Client, error) {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caCert != "" {
		pem, err := os.ReadFile(caCert)
		if err != nil {
			return nil, fmt.Errorf("mcpclient: read ca_cert %s: %w", caCert, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("mcpclient: ca_cert %s contains no valid PEM certificate", caCert)
		}
		tlsCfg.RootCAs = pool
	}
	return &http.Client{
		Transport: &bearerTransport{
			token: token,
			base: &http.Transport{
				TLSClientConfig: tlsCfg,
				Proxy:           nil,
			},
		},
	}, nil
}

// Call invokes an allowed tool with typed arguments and decodes the card's
// StructuredContent into out (when non-nil). userId/subjectId are the
// caller's responsibility (the HTTP layer fills them from the session and
// the configured child — the browser never sets them, spec §5.1).
func (c *Client) Call(ctx context.Context, tool string, args any, out any) error {
	if _, ok := allowedTools[tool]; !ok {
		return fmt.Errorf("%w: %s", ErrToolNotAllowed, tool)
	}

	timeout := c.timeout
	if tool == "medical.download_file" {
		timeout = max(timeout, downloadTimeout)
	}
	if tool == "medical.ask" {
		timeout = max(timeout, askTimeout)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	session, err := c.ensureSession(ctx)
	if err != nil {
		return err
	}

	start := time.Now()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		// A jsonrpc.Error means the server answered — the session is alive.
		// Anything else means the transport/session is gone: mark it dead so
		// the next call reconnects, and surface 502 for this one.
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) {
			c.dropSession(session)
			c.logger.Warn("mcp: call failed", "tool", tool, "error", err, "duration_ms", time.Since(start).Milliseconds())
			return fmt.Errorf("%w: %s: %v", ErrUpstream, tool, err)
		}
		c.logger.Warn("mcp: call failed", "tool", tool, "error", err, "duration_ms", time.Since(start).Milliseconds())
		return fmt.Errorf("mcpclient: call %s: %w", tool, err)
	}

	if result.IsError {
		cardErr := parseCardError(result)
		c.logger.Info("mcp: call", "tool", tool, "error_code", cardErr.Code, "duration_ms", time.Since(start).Milliseconds())
		return cardErr
	}

	if out != nil {
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			return fmt.Errorf("mcpclient: encode %s structured content: %w", tool, err)
		}
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("mcpclient: decode %s structured content: %w", tool, err)
		}
	}

	c.logger.Info("mcp: call", "tool", tool, "duration_ms", time.Since(start).Milliseconds())
	c.logger.Debug("mcp: call detail", "tool", tool, "arguments", args, "result", result.StructuredContent)
	return nil
}

// Close releases the current session (idempotent).
func (c *Client) Close() error {
	c.mu.Lock()
	session := c.session
	c.session = nil
	c.mu.Unlock()
	if session == nil {
		return nil
	}
	return session.Close()
}

func (c *Client) ensureSession(ctx context.Context) (*mcp.ClientSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != nil {
		return c.session, nil
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "miranda-medical-profile", Version: clientVersion}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: c.url, HTTPClient: c.httpClient}, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: connect: %v", ErrUpstream, err)
	}
	c.session = session
	return session, nil
}

// dropSession closes and forgets a dead session, but only if it is still the
// current one — a concurrent call may already have reconnected.
func (c *Client) dropSession(dead *mcp.ClientSession) {
	c.mu.Lock()
	if c.session == dead {
		c.session = nil
	}
	c.mu.Unlock()
	_ = dead.Close()
}

// parseCardError extracts the card's {"code","message"} tool-error text. A
// non-JSON error text still yields a CardError with an empty code — the HTTP
// layer maps unknown codes to 422 rather than leaking the raw text.
func parseCardError(result *mcp.CallToolResult) *CardError {
	var text string
	for _, content := range result.Content {
		if tc, ok := content.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	var envelope struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(text), &envelope); err != nil {
		return &CardError{Message: text}
	}
	return &CardError{Code: envelope.Code, Message: envelope.Message}
}

// bearerTransport injects this service's MCP token into every request.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(req)
}
