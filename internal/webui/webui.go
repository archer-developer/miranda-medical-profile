// Package webui serves the terminal's PWA (spec §3.2, §7): two Go-template
// shells (login and app), content-hashed static assets, the network-only
// service worker at /sw.js and the manifest — the same mechanism as
// Miranda's internal/webui, with the terminal's own branding and the
// medical_profile_lang cookie. No domain data is rendered here: the shells
// bootstrap the SPA, which talks to /api/* only.
package webui

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	texttemplate "text/template"
	"time"

	"github.com/archer-developer/miranda-medical-profile/internal/authclient"
	"github.com/archer-developer/miranda-medical-profile/internal/i18n"
)

//go:embed templates/index.html templates/login.html templates/manifest.webmanifest
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

// InfoProvider is the narrow slice of the auth relay the login page needs:
// whether passkeys are enabled upstream (GET /v1/info, cached 60 s there).
type InfoProvider interface {
	Info(ctx context.Context) (authclient.Info, error)
}

// Handler serves the shells and static assets.
type Handler struct {
	mux           *http.ServeMux
	loginTmpl     *template.Template
	indexTmpl     *template.Template
	manifestTmpl  *texttemplate.Template // JSON output, not HTML
	assetVersion  string
	buildVersion  string
	sessionCookie string
	info          InfoProvider
	logger        *slog.Logger
}

// New builds the web UI handler. sessionCookie is the name httpserver sets
// on login — GET / uses its presence to decide shell vs /login redirect
// (validity is the SPA's /api/session concern, not a per-load auth call).
func New(sessionCookie string, info InfoProvider, logger *slog.Logger) (*Handler, error) {
	loginTmpl, err := template.ParseFS(templatesFS, "templates/login.html")
	if err != nil {
		return nil, fmt.Errorf("webui: parse login template: %w", err)
	}
	indexTmpl, err := template.ParseFS(templatesFS, "templates/index.html")
	if err != nil {
		return nil, fmt.Errorf("webui: parse index template: %w", err)
	}
	manifestTmpl, err := texttemplate.ParseFS(templatesFS, "templates/manifest.webmanifest")
	if err != nil {
		return nil, fmt.Errorf("webui: parse manifest template: %w", err)
	}
	assetVersion, err := staticAssetVersion(staticFS)
	if err != nil {
		return nil, fmt.Errorf("webui: hash static assets: %w", err)
	}

	h := &Handler{
		loginTmpl:     loginTmpl,
		indexTmpl:     indexTmpl,
		manifestTmpl:  manifestTmpl,
		assetVersion:  assetVersion,
		buildVersion:  shortBuildVersion(assetVersion),
		sessionCookie: sessionCookie,
		info:          info,
		logger:        logger,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", h.handleLogin)
	mux.HandleFunc("GET /{$}", h.handleIndex)
	mux.HandleFunc("GET /set-lang", h.handleSetLanguage)
	mux.Handle("GET /static/", http.FileServerFS(staticFS)) // public: the login page needs it
	// The JS catalogs come from internal/i18n (one source for templates,
	// summaries and the browser, spec §7.8); no-cache so a deploy's string
	// changes apply on the next language switch without a URL change.
	mux.HandleFunc("GET /static/i18n/{file}", h.handleLocale)
	// Root-scope service worker: a SW's default scope equals its path
	// prefix, so serving it under /static/ would not cover the app.
	// no-cache so every page load picks up deploys (spec §4.1: it caches
	// nothing itself).
	mux.HandleFunc("GET /sw.js", h.handleServiceWorker)
	// The manifest's own URL must stay fixed (an installed shortcut never
	// re-reads a versioned URL); its icon URLs inside are versioned.
	mux.HandleFunc("GET /static/manifest.webmanifest", h.handleManifest)
	versionedPrefix := "/static/v" + assetVersion + "/"
	mux.Handle("GET "+versionedPrefix, cacheForever(versionedStatic(versionedPrefix)))
	h.mux = mux
	return h, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// staticAssetVersion hashes every embedded static file's content into a
// short digest: stable per build, changes whenever any asset changes, so
// /static/v<version>/ URLs bust every client cache with zero bookkeeping.
func staticAssetVersion(fsys fs.FS) (string, error) {
	sum := sha256.New()
	err := fs.WalkDir(fsys, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		f, err := fsys.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := io.WriteString(sum, path+"\x00"); err != nil {
			return err
		}
		_, err = io.Copy(sum, f)
		return err
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil))[:12], nil
}

// shortBuildVersion identifies the running build for the settings screen:
// the VCS revision when Go stamped it (Miranda's backup.buildVersion
// mechanism), else the asset hash — both change on every deploy. Shortened
// to the asset hash's 12 chars for display.
func shortBuildVersion(assetVersion string) string {
	v := assetVersion
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && s.Value != "" {
				v = s.Value
				break
			}
		}
	}
	if len(v) > 12 {
		v = v[:12]
	}
	return v
}

func versionedStatic(prefix string) http.Handler {
	fileServer := http.FileServerFS(staticFS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := new(http.Request)
		*r2 = *r
		r2.URL = new(url.URL)
		*r2.URL = *r.URL
		r2.URL.Path = "/static/" + strings.TrimPrefix(r.URL.Path, prefix)
		fileServer.ServeHTTP(w, r2)
	})
}

func cacheForever(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) handleServiceWorker(w http.ResponseWriter, _ *http.Request) {
	data, err := staticFS.ReadFile("static/js/sw.js")
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/javascript")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

func (h *Handler) handleManifest(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	_ = h.manifestTmpl.Execute(w, manifestData{AssetVersion: h.assetVersion})
}

func (h *Handler) handleLocale(w http.ResponseWriter, r *http.Request) {
	lang := strings.TrimSuffix(r.PathValue("file"), ".json")
	if !i18n.IsSupported(lang) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(i18n.Strings(lang))
}

type manifestData struct {
	AssetVersion string
}

// pageData is what both shells render with: the resolved language, its
// catalog (template strings + the inlined window.PROFILE_I18N for the JS) and
// the build's asset version.
type pageData struct {
	Lang         string
	Strings      map[string]string
	StringsJSON  template.JS
	AssetVersion string
	BuildVersion string
}

func (h *Handler) baseData(r *http.Request) pageData {
	lang := i18n.Resolve(cookieValue(r, i18n.LangCookie), r.Header.Get("Accept-Language"))
	strings := i18n.Strings(lang)
	return pageData{
		Lang:         lang,
		Strings:      strings,
		StringsJSON:  stringsJSON(strings),
		AssetVersion: h.assetVersion,
		BuildVersion: h.buildVersion,
	}
}

type loginPageData struct {
	pageData
	WebAuthnEnabled bool
	Expired         bool
	Languages       []languageOption
}

func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	data := loginPageData{
		pageData:  h.baseData(r),
		Expired:   r.URL.Query().Has("expired"),
		Languages: languageOptions(i18n.Resolve(cookieValue(r, i18n.LangCookie), r.Header.Get("Accept-Language"))),
	}
	// Fail soft: an auth outage hides the passkey button but never blocks
	// the password form — at night the page must always render.
	info, err := h.info.Info(r.Context())
	if err != nil {
		h.logger.Warn("webui: auth info failed, hiding passkey login", "error", err)
	} else {
		data.WebAuthnEnabled = info.WebAuthnEnabled
	}

	// no-store: the shell must never be cached at a fixed URL (Miranda's
	// handleIndex reasoning applies to both shells here).
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.loginTmpl.Execute(w, data)
}

func (h *Handler) handleIndex(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(h.sessionCookie); err != nil || cookie.Value == "" {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.indexTmpl.Execute(w, h.baseData(r))
}

type languageOption struct {
	Code   string
	Label  string
	Active bool
}

// languageLabels: each language named in itself (spec §7.8).
var languageLabels = map[string]string{"en": "English", "be": "Беларуская", "ru": "Русский"}

func languageOptions(active string) []languageOption {
	opts := make([]languageOption, 0, len(i18n.Languages))
	for _, code := range i18n.Languages {
		opts = append(opts, languageOption{Code: code, Label: languageLabels[code], Active: code == active})
	}
	return opts
}

// handleSetLanguage is the no-JS fallback path (the SPA updates the cookie
// client-side for instant apply, spec §7.8): set the cookie, redirect back.
func (h *Handler) handleSetLanguage(w http.ResponseWriter, r *http.Request) {
	if lang := r.URL.Query().Get("lang"); i18n.IsSupported(lang) {
		http.SetCookie(w, &http.Cookie{
			Name:     i18n.LangCookie,
			Value:    lang,
			Path:     "/",
			SameSite: http.SameSiteLaxMode,
			MaxAge:   int((365 * 24 * time.Hour).Seconds()),
			// Not HttpOnly: the SPA writes it too; not Secure: it is a
			// preference, not a credential, and local dev runs on http.
		})
	}
	http.Redirect(w, r, safeRedirectTarget(r.URL.Query().Get("next")), http.StatusSeeOther)
}

// safeRedirectTarget only allows same-site path-absolute targets, so ?next=
// cannot bounce a user off-site.
func safeRedirectTarget(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		return "/"
	}
	return next
}

func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

func stringsJSON(strings map[string]string) template.JS {
	data, err := json.Marshal(strings)
	if err != nil {
		return "null"
	}
	return template.JS(data)
}
