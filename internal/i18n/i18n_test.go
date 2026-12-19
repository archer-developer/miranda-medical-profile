package i18n

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// S-67 (server side): every locale carries exactly the same key set, so a
// missing translation fails the build instead of leaking a key into the UI.
func TestLocales_KeySetsIdentical(t *testing.T) {
	reference := Strings("ru")
	require.NotEmpty(t, reference)
	for _, lang := range Languages {
		strings := Strings(lang)
		for key := range reference {
			assert.Contains(t, strings, key, "locale %s is missing key %s", lang, key)
		}
		for key := range strings {
			assert.Contains(t, reference, key, "locale %s has extra key %s", lang, key)
		}
	}
}

func TestResolve(t *testing.T) {
	cases := []struct {
		name, cookie, accept, want string
	}{
		{"cookie wins", "en", "ru", "en"},
		{"unsupported cookie falls through", "fr", "be", "be"},
		{"accept-language primary subtag", "", "be-BY,ru;q=0.9,en;q=0.8", "be"},
		{"accept-language order", "", "ru,en", "ru"},
		{"no match falls back to ru", "", "fr-FR,de", "ru"},
		{"nothing set falls back to ru", "", "", "ru"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, Resolve(tc.cookie, tc.accept))
		})
	}
}

func TestStrings_Fallback(t *testing.T) {
	assert.Equal(t, Strings(Default), Strings("xx"))
	assert.True(t, IsSupported("be"))
	assert.False(t, IsSupported("xx"))
}
