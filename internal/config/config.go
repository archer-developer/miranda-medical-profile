// Package config loads the service's YAML configuration and merges it over
// built-in defaults, following the family's skeleton pattern: Default()
// populates every field, Load() applies yaml.Unmarshal on top of it once per
// file for a cheap partial merge, validate() rejects values that Default()
// would never produce but a hand-edited file could.
//
// config/config.yaml.dist is the single documented template; real
// config/*.yaml files are gitignored overrides applied in alphabetical order.
//
// public_origin is a deployment fact with no safe default (passkeys and PWA
// install need the exact https origin), so validate() rejects it when unset.
package config

import (
	"fmt"
	"net/url"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the root of the configuration tree.
type Config struct {
	HTTPAddr     string            `yaml:"http_addr"`
	PublicOrigin string            `yaml:"public_origin"`
	Auth         AuthConfig        `yaml:"auth"`
	MedicalCard  MedicalCardConfig `yaml:"medical_card"`
	Logging      LoggingConfig     `yaml:"logging"`
}

// AuthConfig points at miranda-auth. This service is a verify-only client
// (key_release: false): it relays logins and introspects sessions, never
// unlocks or reads keys (miranda-auth ADR 001).
type AuthConfig struct {
	URL                string        `yaml:"url"`
	TokenEnv           string        `yaml:"token_env"`
	CACert             string        `yaml:"ca_cert"`
	IntrospectCacheTTL time.Duration `yaml:"introspect_cache_ttl"`
}

// MedicalCardConfig points at the medical card's MCP endpoint. The service
// holds its own token, never shared with Miranda; the card restricts it to
// the three read tools through the token's allowed_tools.
type MedicalCardConfig struct {
	URL      string        `yaml:"url"`
	TokenEnv string        `yaml:"token_env"`
	CACert   string        `yaml:"ca_cert"`
	Timeout  time.Duration `yaml:"timeout"`
}

// LoggingConfig controls slog output: level, directory and optional
// lumberjack rotation. Zero size/backups mean no rotation.
type LoggingConfig struct {
	Level      string `yaml:"level"`
	Dir        string `yaml:"dir"`
	MaxSizeMB  int    `yaml:"max_size_mb"`
	MaxBackups int    `yaml:"max_backups"`
}

// Default returns the built-in configuration. public_origin has no safe
// default and must come from a real config file.
func Default() Config {
	return Config{
		HTTPAddr: "127.0.0.1:8798",
		Auth: AuthConfig{
			URL:                "https://127.0.0.1:8795",
			TokenEnv:           "MIRANDA_AUTH_CLIENT_TOKEN_MEDICAL_PROFILE",
			IntrospectCacheTTL: 60 * time.Second,
		},
		MedicalCard: MedicalCardConfig{
			URL:      "https://127.0.0.1:8791/mcp",
			TokenEnv: "MEDICAL_CARD_MCP_TOKEN_MEDICAL_PROFILE",
			Timeout:  10 * time.Second,
		},
		Logging: LoggingConfig{Level: "info", Dir: "logs"},
	}
}

// Load reads each YAML file in paths, in order, and merges it over
// Default(). A missing file is skipped; later files win field-by-field.
func Load(paths ...string) (Config, error) {
	cfg := Default()
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return cfg, fmt.Errorf("config: read %s: %w", path, err)
		}
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return cfg, fmt.Errorf("config: parse %s: %w", path, err)
		}
	}
	if err := cfg.validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (c Config) validate() error {
	if c.HTTPAddr == "" {
		return fmt.Errorf("config: http_addr must not be empty")
	}
	if err := validateHTTPSOrigin(c.PublicOrigin); err != nil {
		return fmt.Errorf("config: public_origin: %w", err)
	}
	if c.Auth.URL == "" {
		return fmt.Errorf("config: auth.url must not be empty")
	}
	if c.Auth.TokenEnv == "" {
		return fmt.Errorf("config: auth.token_env must not be empty")
	}
	if c.Auth.IntrospectCacheTTL <= 0 {
		return fmt.Errorf("config: auth.introspect_cache_ttl must be positive")
	}
	if c.MedicalCard.URL == "" {
		return fmt.Errorf("config: medical_card.url must not be empty")
	}
	if c.MedicalCard.TokenEnv == "" {
		return fmt.Errorf("config: medical_card.token_env must not be empty")
	}
	if c.MedicalCard.Timeout <= 0 {
		return fmt.Errorf("config: medical_card.timeout must be positive")
	}
	switch c.Logging.Level {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("config: logging.level must be one of debug|info|warn|error, got %q", c.Logging.Level)
	}
	if c.Logging.Dir == "" {
		return fmt.Errorf("config: logging.dir must not be empty")
	}
	if c.Logging.MaxSizeMB < 0 || c.Logging.MaxBackups < 0 {
		return fmt.Errorf("config: logging.max_size_mb and logging.max_backups must not be negative")
	}
	return nil
}

// validateHTTPSOrigin requires an absolute https origin (scheme + host, no
// path): passkeys and PWA install need a trusted https origin.
func validateHTTPSOrigin(raw string) error {
	if raw == "" {
		return fmt.Errorf("must be set (https://medical-profile.<MIRANDA_HOST>)")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("not a valid URL: %w", err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("must be an absolute https origin, got %q", raw)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("must be an origin without a path, got %q", raw)
	}
	return nil
}
