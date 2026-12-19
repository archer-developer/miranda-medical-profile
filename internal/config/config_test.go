package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeCfg(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.yaml")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	return p
}

func TestLoad_DefaultsPlusOrigin(t *testing.T) {
	cfg, err := Load(writeCfg(t, "public_origin: https://medical-profile.example.net\n"))
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:8798", cfg.HTTPAddr)
	assert.Equal(t, "MEDICAL_CARD_MCP_TOKEN_MEDICAL_PROFILE", cfg.MedicalCard.TokenEnv)
}

func TestLoad_RejectsBadValues(t *testing.T) {
	tests := map[string]string{
		"no origin":       "http_addr: 127.0.0.1:1\n",
		"http origin":     "public_origin: http://x.example.net\n",
		"origin path":     "public_origin: https://x.example.net/app\n",
		"bad level":       "public_origin: https://x.example.net\nlogging:\n  level: loud\n",
		"zero card limit": "public_origin: https://x.example.net\nmedical_card:\n  timeout: 0s\n",
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeCfg(t, body))
			assert.Error(t, err)
		})
	}
}
