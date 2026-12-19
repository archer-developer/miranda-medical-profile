package httpserver

import (
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Data routes. Every handler binds identity server-side: userId is the
// introspected session username and subjectId is never sent, so the card
// answers about the caller's own data only. The browser supplies nothing
// that selects a person.

func (s *Server) registerDataRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/profile", s.requireSession(s.handleProfile))
	mux.HandleFunc("GET /api/documents", s.requireSession(s.handleDocuments))
	mux.HandleFunc("GET /api/documents/file/{fileId}", s.requireSession(s.handleDocumentFile))
	mux.HandleFunc("POST /api/labs/explain", s.requireSession(s.handleExplainLab))
}

// GET /api/profile: the card's medical.profile snapshot passed through in
// the card's own format — content is never reinterpreted here (the UI
// localises labels, never medical content). Unknown future sections simply
// ride along; the UI ignores what it does not render.
func (s *Server) handleProfile(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromCtx(r.Context())
	var profile json.RawMessage
	err := s.card.Call(r.Context(), "medical.profile", map[string]any{
		"userId": sess.User.Username,
		"format": "json",
	}, &profile)
	if err != nil {
		writeCardError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"profile":     profile,
		"generatedAt": time.Now().UTC().Format(time.RFC3339),
	})
}

// GET /api/documents: the caller's documents, newest medical event first
// (the card sorts). Each item carries fileId, the handle for the file route.
func (s *Server) handleDocuments(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromCtx(r.Context())
	var out json.RawMessage
	err := s.card.Call(r.Context(), "medical.list_documents", map[string]any{
		"userId": sess.User.Username,
	}, &out)
	if err != nil {
		writeCardError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// inlineTypes are the content types safe and useful to render in the
// browser's own viewer. Anything else (HTML, SVG, scripts, unknown) is
// always served as an attachment, so a stored document can never execute
// in this origin.
var inlineTypes = map[string]bool{
	"application/pdf": true,
	"image/jpeg":      true,
	"image/png":       true,
	"image/gif":       true,
	"image/webp":      true,
	"text/plain":      true,
}

type downloadedFile struct {
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
	Data        []byte `json:"data"` // the card sends base64; encoding/json decodes it
}

// GET /api/documents/file/{fileId}[?disposition=inline]: streams the original
// file via medical.download_file, which re-checks ownership/sharing on every
// call (card ADR 003). The default is a download; inline asks for the
// browser viewer and is honoured only for inlineTypes.
func (s *Server) handleDocumentFile(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromCtx(r.Context())
	fileID := r.PathValue("fileId")
	if fileID == "" {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "file not found")
		return
	}

	var file downloadedFile
	err := s.card.Call(r.Context(), "medical.download_file", map[string]any{
		"userId": sess.User.Username,
		"fileId": fileID,
	}, &file)
	if err != nil {
		writeCardError(w, err)
		return
	}

	ctype := "application/octet-stream"
	if mt, _, err := mime.ParseMediaType(file.ContentType); err == nil {
		ctype = mt
	}
	// inline only for the safe viewer types; everything else is a download
	// (attachment + nosniff + sandbox keeps it inert in the browser).
	disposition := "attachment"
	if r.URL.Query().Get("disposition") == "inline" && inlineTypes[ctype] {
		disposition = "inline"
	}

	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Disposition", contentDisposition(disposition, file.Filename))
	h.Set("Content-Length", strconv.Itoa(len(file.Data)))
	h.Set("X-Content-Type-Options", "nosniff")
	// Belt and braces: anything but a PDF is sandboxed away from this
	// origin's cookies and scripts. PDFs are exempt because Chrome's built-in
	// viewer refuses to render a CSP-sandboxed document; a PDF's own scripts
	// run inside that viewer, not in this origin.
	if ctype != "application/pdf" {
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:")
	}
	h.Set("Cache-Control", "private, no-store")
	_, _ = w.Write(file.Data)
}

// contentDisposition builds an RFC 6266/5987 header: an ASCII fallback plus
// the percent-encoded UTF-8 name (document names are routinely Cyrillic).
func contentDisposition(kind, filename string) string {
	if filename == "" {
		filename = "document"
	}
	var ascii strings.Builder
	for _, r := range filename {
		switch {
		case r < 0x20 || r > 0x7e || r == '"' || r == '\\' || r == '%':
			ascii.WriteByte('_')
		default:
			ascii.WriteRune(r)
		}
	}
	return kind + `; filename="` + ascii.String() + `"; filename*=UTF-8''` + url.PathEscape(filename)
}
