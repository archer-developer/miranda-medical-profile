package mcpclient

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
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testCardToken = "card-token-secret"

type docEntry struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type listDocsInput struct {
	UserID string `json:"userId"`
}

type listDocsOutput struct {
	Documents []docEntry `json:"documents"`
	Truncated bool       `json:"truncated"`
}

// fakeCard runs a real go-sdk MCP server over TLS with this service's bearer
// check, counting every request that reaches it so "refused before network"
// is observable.
type fakeCard struct {
	requests atomic.Int64
}

func (f *fakeCard) server() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "fake-card", Version: "0.1.0"}, nil)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "medical.list_documents",
		Description: "fake: one diaper entry",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in listDocsInput) (*mcp.CallToolResult, listDocsOutput, error) {
		out := listDocsOutput{Documents: []docEntry{{ID: "doc1", Title: "CBC"}}}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "1 diaper"}}}, out, nil
	})

	// An LLM tool the card exposes but this service must never reach.
	mcp.AddTool(s, &mcp.Tool{
		Name:        "medical.ask",
		Description: "fake: LLM tool",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, struct{}, error) {
		return nil, struct{}{}, nil
	})

	// Allowed tools with controlled failure modes (raw handlers give full
	// control over IsError and the error text).
	objectSchema := &jsonschema.Schema{Type: "object"}
	s.AddTool(&mcp.Tool{
		Name:        "medical.profile",
		Description: "fake: failure modes chosen by the \"mode\" argument",
		InputSchema: objectSchema,
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct {
			Mode string `json:"mode"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &args)
		switch args.Mode {
		case "plain":
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "plain failure text"}}}, nil
		case "slow":
			select {
			case <-time.After(300 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
		}
		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{&mcp.TextContent{Text: `{"code":"USER_NOT_FOUND","message":"no access"}`}},
		}, nil
	})

	return s
}

func startFakeCard(t *testing.T, timeout time.Duration, logger *slog.Logger) (*Client, *httptest.Server, *fakeCard) {
	t.Helper()
	f := &fakeCard{}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return f.server() }, nil)
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testCardToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.requests.Add(1)
		handler.ServeHTTP(w, r)
	})
	srv := httptest.NewTLSServer(wrapped)
	t.Cleanup(srv.Close)

	caPath := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: srv.Certificate().Raw,
	}), 0o644))

	c, err := New(Config{URL: srv.URL, Token: testCardToken, CACert: caPath, Timeout: timeout}, logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c, srv, f
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
}

func TestCall_DecodesStructuredContent(t *testing.T) {
	c, _, _ := startFakeCard(t, 2*time.Second, discardLogger())

	var out listDocsOutput
	err := c.Call(context.Background(), "medical.list_documents", listDocsInput{UserID: "alice"}, &out)
	require.NoError(t, err)
	require.Len(t, out.Documents, 1)
	assert.Equal(t, "doc1", out.Documents[0].ID)
	assert.False(t, out.Truncated)
}

func TestCall_DisallowedTool_RefusedBeforeNetwork(t *testing.T) {
	c, _, f := startFakeCard(t, 2*time.Second, discardLogger())

	err := c.Call(context.Background(), "medical.get_document", struct{}{}, nil)
	assert.ErrorIs(t, err, ErrToolNotAllowed)
	assert.Equal(t, int64(0), f.requests.Load(), "no request may reach the card")
}

func TestCall_LLMAndWriteTools_Refused(t *testing.T) {
	c, _, f := startFakeCard(t, 2*time.Second, discardLogger())

	// S-22: every write tool name is refused client-side, even ones the fake
	// does not register. (medical.ask is allowed since the lab explanation.)
	for _, name := range []string{
		"medical.upload_document", "medical.log_feeding", "medical.get_document",
		"medical.reprocess_document", "execute_code", "speak",
	} {
		err := c.Call(context.Background(), name, struct{}{}, nil)
		assert.ErrorIs(t, err, ErrToolNotAllowed, name)
	}
	assert.Equal(t, int64(0), f.requests.Load())
}

func TestCall_CardErrorCarriesCode(t *testing.T) {
	c, _, _ := startFakeCard(t, 2*time.Second, discardLogger())

	err := c.Call(context.Background(), "medical.profile", struct{}{}, nil)
	var cardErr *CardError
	require.ErrorAs(t, err, &cardErr)
	assert.Equal(t, "USER_NOT_FOUND", cardErr.Code)
	assert.Equal(t, "no access", cardErr.Message)
}

func TestCall_NonJSONToolErrorStillCardError(t *testing.T) {
	c, _, _ := startFakeCard(t, 2*time.Second, discardLogger())

	err := c.Call(context.Background(), "medical.profile", map[string]any{"mode": "plain"}, nil)
	var cardErr *CardError
	require.ErrorAs(t, err, &cardErr)
	assert.Empty(t, cardErr.Code)
	assert.Equal(t, "plain failure text", cardErr.Message)
}

func TestCall_TimeoutIsUpstream(t *testing.T) {
	c, _, _ := startFakeCard(t, 50*time.Millisecond, discardLogger())

	err := c.Call(context.Background(), "medical.profile", map[string]any{"mode": "slow"}, nil)
	assert.ErrorIs(t, err, ErrUpstream)
}

func TestCall_ReconnectsAfterSessionClose(t *testing.T) {
	c, _, _ := startFakeCard(t, 2*time.Second, discardLogger())

	var out listDocsOutput
	require.NoError(t, c.Call(context.Background(), "medical.list_documents", listDocsInput{UserID: "alice"}, &out))
	require.NoError(t, c.Close())
	// The next call must establish a fresh session, not fail on the dead one.
	require.NoError(t, c.Call(context.Background(), "medical.list_documents", listDocsInput{UserID: "alice"}, &out))
	assert.Len(t, out.Documents, 1)
}

func TestCall_TransportFailureIsUpstream(t *testing.T) {
	c, srv, _ := startFakeCard(t, 2*time.Second, discardLogger())
	srv.Close()

	err := c.Call(context.Background(), "medical.list_documents", listDocsInput{UserID: "alice"}, nil)
	assert.ErrorIs(t, err, ErrUpstream)
}

func TestTLS_WrongCA_Fails(t *testing.T) {
	f := &fakeCard{}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return f.server() }, nil)
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)

	caPath := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caPath, unrelatedCertPEM(t), 0o644))
	c, err := New(Config{URL: srv.URL, Token: testCardToken, CACert: caPath, Timeout: 2 * time.Second}, discardLogger())
	require.NoError(t, err)

	err = c.Call(context.Background(), "medical.list_documents", listDocsInput{UserID: "alice"}, nil)
	assert.ErrorIs(t, err, ErrUpstream)
}

func TestNew_RejectsBadConfig(t *testing.T) {
	logger := discardLogger()

	_, err := New(Config{URL: "http://127.0.0.1:8791/mcp", Token: "t", Timeout: time.Second}, logger)
	assert.ErrorContains(t, err, "https")

	_, err = New(Config{URL: "https://127.0.0.1:8791/mcp", Token: "", Timeout: time.Second}, logger)
	assert.ErrorContains(t, err, "token")

	_, err = New(Config{URL: "https://127.0.0.1:8791/mcp", Token: "t", Timeout: 0}, logger)
	assert.ErrorContains(t, err, "timeout")

	_, err = New(Config{URL: "https://127.0.0.1:8791/mcp", Token: "t", Timeout: time.Second, CACert: "/nonexistent.pem"}, logger)
	assert.ErrorContains(t, err, "ca_cert")
}

func TestNoTokenInLogs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, _, _ := startFakeCard(t, 2*time.Second, logger)

	var out listDocsOutput
	require.NoError(t, c.Call(context.Background(), "medical.list_documents", listDocsInput{UserID: "alice"}, &out))
	assert.NotContains(t, buf.String(), testCardToken)
}

// unrelatedCertPEM generates a fresh self-signed certificate that no
// httptest server trusts or serves (httptest's built-in cert is shared).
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
