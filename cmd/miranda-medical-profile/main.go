// Command miranda-medical-profile is the backend (BFF) of the medical
// profile PWA: a thin client that shows a signed-in user their own profile
// and documents from the Miranda medical card, with login through
// miranda-auth. It stores no data and calls no LLM.
//
// Bootstrap: envfile.Load(.env) -> list config/*.yaml (configFilePaths) ->
// config.Load(paths...) -> build the real logger -> check both upstream
// tokens are set -> construct the auth client, the medical-card MCP client
// and the browser-facing HTTP server -> serve until SIGINT/SIGTERM, then
// shut down gracefully.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"

	"github.com/archer-developer/miranda-medical-profile/internal/authclient"
	"github.com/archer-developer/miranda-medical-profile/internal/config"
	"github.com/archer-developer/miranda-medical-profile/internal/envfile"
	"github.com/archer-developer/miranda-medical-profile/internal/httpserver"
	"github.com/archer-developer/miranda-medical-profile/internal/mcpclient"
)

const (
	dotEnvPath       = ".env"
	defaultConfigDir = "config"
	configDirEnv     = "MEDICAL_PROFILE_CONFIG_DIR"
	shutdownTimeout  = 10 * time.Second
	logFileName      = "miranda-medical-profile.log"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	if err := envfile.Load(dotEnvPath); err != nil {
		logger.Warn("failed to load .env, continuing with process environment", "error", err)
	}

	cfgDir := defaultConfigDir
	if v := os.Getenv(configDirEnv); v != "" {
		cfgDir = v
	}

	configPaths, err := configFilePaths(cfgDir, logger)
	if err != nil {
		logger.Error("fatal", "error", err)
		os.Exit(1)
	}

	cfg, err := config.Load(configPaths...)
	if err != nil {
		logger.Error("fatal", "error", err)
		os.Exit(1)
	}

	realLogger, closeLogger, err := buildLogger(cfg.Logging)
	if err != nil {
		logger.Error("fatal", "error", err)
		os.Exit(1)
	}
	defer closeLogger()
	logger = realLogger

	if err := run(cfg, logger); err != nil {
		logger.Error("fatal", "error", err)
		os.Exit(1)
	}
}

// configFilePaths lists the real config override files: every regular file
// directly under cfgDir whose name ends in ".yaml", sorted by name
// (os.ReadDir guarantees this) so the merge order is deterministic.
// config.yaml.dist is deliberately excluded — it doesn't end in plain
// ".yaml".
//
// os.ReadDir is used instead of filepath.Glob deliberately: Glob treats
// cfgDir as pattern syntax and reports "no matches, no error" for a
// directory that doesn't exist or can't be read — indistinguishable from
// "no overrides" even when it's a real misconfiguration. A missing cfgDir
// is logged so a typo'd MEDICAL_PROFILE_CONFIG_DIR is visible.
func configFilePaths(cfgDir string, logger *slog.Logger) ([]string, error) {
	entries, err := os.ReadDir(cfgDir)
	if err != nil {
		if os.IsNotExist(err) {
			logger.Warn("config directory not found, using built-in defaults", "dir", cfgDir)
			return nil, nil
		}
		return nil, fmt.Errorf("main: read config dir %s: %w", cfgDir, err)
	}

	var paths []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		paths = append(paths, filepath.Join(cfgDir, entry.Name()))
	}

	logger.Info("config files discovered", "dir", cfgDir, "paths", paths)
	return paths, nil
}

func run(cfg config.Config, logger *slog.Logger) error {
	// Both upstreams authenticate with static tokens named by config; an
	// empty token must fail closed at startup, never at the first request.
	authToken := os.Getenv(cfg.Auth.TokenEnv)
	if authToken == "" {
		return fmt.Errorf("main: environment variable %s is not set — refusing to start without an upstream token", cfg.Auth.TokenEnv)
	}
	cardToken := os.Getenv(cfg.MedicalCard.TokenEnv)
	if cardToken == "" {
		return fmt.Errorf("main: environment variable %s is not set — refusing to start without an upstream token", cfg.MedicalCard.TokenEnv)
	}

	auth, err := authclient.New(authclient.Config{
		URL:      cfg.Auth.URL,
		Token:    authToken,
		CACert:   cfg.Auth.CACert,
		CacheTTL: cfg.Auth.IntrospectCacheTTL,
	}, logger)
	if err != nil {
		return err
	}
	card, err := mcpclient.New(mcpclient.Config{
		URL:     cfg.MedicalCard.URL,
		Token:   cardToken,
		CACert:  cfg.MedicalCard.CACert,
		Timeout: cfg.MedicalCard.Timeout,
	}, logger)
	if err != nil {
		return err
	}
	defer func() { _ = card.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	handler := httpserver.New(auth, card, logger)
	httpServer := &http.Server{Addr: cfg.HTTPAddr, Handler: handler}

	logger.Info("medical-profile ready", "addr", cfg.HTTPAddr, "public_origin", cfg.PublicOrigin)

	return serveUntilInterrupted(ctx, httpServer, logger)
}

func serveUntilInterrupted(ctx context.Context, httpServer *http.Server, logger *slog.Logger) error {
	errCh := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", httpServer.Addr)
		errCh <- httpServer.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		logger.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	}
}

// buildLogger writes every record to stdout (what systemd/journalctl sees)
// and to logs/miranda-medical-profile.log . Rotation is optional:
// with max_size_mb > 0 the file goes through lumberjack, otherwise it is a
// plain append-only file — "no rotation" must not silently become
// lumberjack's built-in 100 MB default.
func buildLogger(cfg config.LoggingConfig) (*slog.Logger, func(), error) {
	noop := func() {}

	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.Level)); err != nil {
		return nil, noop, fmt.Errorf("main: invalid logging.level %q: %w", cfg.Level, err)
	}

	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return nil, noop, fmt.Errorf("main: create log dir: %w", err)
	}
	logPath := filepath.Join(cfg.Dir, logFileName)

	var fileWriter io.Writer
	var closeFile func()
	if cfg.MaxSizeMB > 0 {
		lj := &lumberjack.Logger{
			Filename:   logPath,
			MaxSize:    cfg.MaxSizeMB,
			MaxBackups: cfg.MaxBackups,
		}
		fileWriter = lj
		closeFile = func() { _ = lj.Close() }
	} else {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, noop, fmt.Errorf("main: open log %s: %w", logPath, err)
		}
		fileWriter = f
		closeFile = func() { _ = f.Close() }
	}

	handler := slog.NewTextHandler(io.MultiWriter(os.Stdout, fileWriter), &slog.HandlerOptions{Level: level})
	return slog.New(handler), closeFile, nil
}
