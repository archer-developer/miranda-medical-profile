package httpserver

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

// POST /api/labs/explain: a short "what is this parameter, and what does it
// mean for me" text, produced by the card's medical.ask (the LLM lives in the
// card; this service embeds none). The browser sends only what it displays —
// the parameter name and its latest value — never a free-form question and
// never a person: the prompt is built here, userId is the session user, and
// subjectId is not sent, so the card reasons over the caller's own record.

const maxExplainField = 120

type explainRequest struct {
	Name     string `json:"name"`
	Specimen string `json:"specimen"`
	Value    string `json:"value"` // as displayed, e.g. "5.2 ммоль/л"
	Date     string `json:"date"`  // as displayed
	Lang     string `json:"lang"`
}

func (s *Server) handleExplainLab(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromCtx(r.Context())
	var req explainRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid body")
		return
	}
	if clean(req.Name) == "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "name is required")
		return
	}
	var out struct {
		Answer string `json:"answer"`
	}
	err := s.card.Call(r.Context(), "medical.ask", map[string]any{
		"userId":   sess.User.Username,
		"question": explainPrompt(req),
		// Each explanation is its own conversation: a shared id would feed
		// earlier, unrelated explanations into the next as history.
		"sessionId": newExplainSessionID(),
	}, &out)
	if err != nil {
		writeCardError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]string{"answer": strings.TrimSpace(out.Answer)})
}

func newExplainSessionID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "medical-profile-explain-" + hex.EncodeToString(b)
}

// clean makes a browser-supplied string safe to embed in the prompt: single
// line (no way to fake extra instructions on new lines), no control
// characters, bounded length.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxExplainField {
		s = string([]rune(s)[:maxExplainField])
	}
	return s
}

var explainLanguages = map[string]string{"ru": "Russian", "be": "Belarusian", "en": "English"}

// explainPrompt is the question sent to medical.ask. It asks for a SHORT
// answer in a fixed shape the UI can show as two paragraphs; the card's own
// system prompt already forbids medication/dose/treatment advice and demands
// grounding in tool results, repeated here because this text is shown to a
// patient without a clinician in between.
func explainPrompt(r explainRequest) string {
	lang, ok := explainLanguages[r.Lang]
	if !ok {
		lang = "Russian"
	}
	subject := fmt.Sprintf("the lab parameter «%s»", clean(r.Name))
	if sp := clean(r.Specimen); sp != "" {
		subject += fmt.Sprintf(" (specimen: %s)", sp)
	}
	latest := ""
	if v := clean(r.Value); v != "" {
		latest = fmt.Sprintf(" My latest value shown in my record: %s", v)
		if d := clean(r.Date); d != "" {
			latest += fmt.Sprintf(" (%s)", d)
		}
		latest += "."
	}
	return fmt.Sprintf(`Briefly explain %s to me.%s
Use your tools: look up my earlier values of this parameter, and my active diagnoses, chronic conditions and medications, as far as they are relevant.
Reply in at most 110 words, as plain text with no markdown, lists or headings, in exactly two short paragraphs separated by a blank line:
1. What this parameter is and what it shows in general, including what a high and a low value usually mean.
2. What it means for me: where my latest value stands against the reference range, the trend if I have earlier values, and a connection to my diagnoses or medications only if my record really supports one. If nothing in my record relates to this parameter, say that in one sentence.
Do not recommend any medication, dose or treatment. Reply in %s.`, subject, latest, lang)
}
