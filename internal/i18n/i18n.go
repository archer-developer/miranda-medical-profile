// Package i18n holds the terminal UI's translation catalog (English,
// Belarusian, Russian) as embedded JSON, one flat key->string map per
// language, following Miranda's internal/webui/i18n structure (spec §7.8).
// The same catalog serves the Go templates, the day-entry summaries and the
// browser JS (served at /static/i18n/<lang>.json), so every UI string has
// exactly one home (S-67).
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed locales/*.json
var localesFS embed.FS

// Default is the fallback when neither the cookie nor Accept-Language
// matches a supported language (spec S-68).
const Default = "ru"

// Languages are the supported locale codes, in the Settings order (§7.8).
var Languages = []string{"en", "be", "ru"}

// LangCookie is the per-device language preference the server reads to
// render shells and summaries in the right language (spec §4.1).
const LangCookie = "medical_profile_lang"

var catalog map[string]map[string]string

func init() {
	catalog = make(map[string]map[string]string, len(Languages))
	for _, lang := range Languages {
		data, err := localesFS.ReadFile("locales/" + lang + ".json")
		if err != nil {
			// The locale files are embedded at build time; a missing one is
			// a packaging bug, not a runtime condition to handle gracefully.
			panic(fmt.Sprintf("i18n: missing embedded locale %q: %v", lang, err))
		}
		var strings map[string]string
		if err := json.Unmarshal(data, &strings); err != nil {
			panic(fmt.Sprintf("i18n: invalid locale %q: %v", lang, err))
		}
		catalog[lang] = strings
	}
}

// IsSupported reports whether lang is one of Languages.
func IsSupported(lang string) bool {
	_, ok := catalog[lang]
	return ok
}

// Strings returns the full translation map for lang, falling back to
// Default if lang isn't supported.
func Strings(lang string) map[string]string {
	if strings, ok := catalog[lang]; ok {
		return strings
	}
	return catalog[Default]
}

// Resolve picks the request language: the medical_profile_lang cookie first,
// then the best Accept-Language match among en/be/ru, then Default (S-68).
// Accept-Language is matched by primary subtag in the client's order;
// q-values are not weighed — the browser sends its preference order.
func Resolve(cookieValue, acceptLanguage string) string {
	if IsSupported(cookieValue) {
		return cookieValue
	}
	for _, part := range strings.Split(acceptLanguage, ",") {
		tag := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		primary := strings.ToLower(strings.SplitN(tag, "-", 2)[0])
		if IsSupported(primary) {
			return primary
		}
	}
	return Default
}
