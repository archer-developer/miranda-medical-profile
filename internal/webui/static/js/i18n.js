// Localization shared by every module: the catalog is injected server-side
// as window.PROFILE_I18N (internal/i18n, the same files the Go templates
// use), and a language change swaps it in place from /static/i18n/<lang>.json
// — no data reload. Dates go through Intl for the active locale.

let strings = window.PROFILE_I18N || {};

/** Translate `key`; %d / %s placeholders are filled by `args` in order. */
export function t(key, ...args) {
  let s = strings[key] || key;
  for (const a of args) s = s.replace(/%[ds]/, String(a));
  return s;
}

export function locale() {
  return document.documentElement.lang || "ru";
}

/** Swap the catalog + <html lang> + the cookie; screens re-render on the
 *  "profile:lang" event. Data is never re-fetched for a language change. */
export async function setLanguage(lang) {
  const res = await fetch(`/static/i18n/${lang}.json`, { cache: "no-cache" });
  if (!res.ok) throw new Error(`i18n: ${lang} unavailable`);
  strings = await res.json();
  window.PROFILE_I18N = strings;
  document.documentElement.lang = lang;
  document.cookie = `medical_profile_lang=${lang}; path=/; max-age=31536000; SameSite=Lax`;
  window.dispatchEvent(new CustomEvent("profile:lang", { detail: lang }));
}

/** Apply the catalog to every [data-i18n] element in the shell. */
export function applyShell() {
  document.querySelectorAll("[data-i18n]").forEach((el) => {
    el.textContent = t(el.dataset.i18n);
  });
}

/** "12 мар 2025" — a calendar date from "YYYY-MM-DD" or RFC 3339; "" when
 *  the value is missing or unparseable (the card's dates are free-form
 *  enough that showing the raw text beats showing "Invalid Date"). */
export function fmtDate(value) {
  if (!value) return "";
  const d = new Date(/^\d{4}-\d{2}-\d{2}$/.test(value) ? value + "T00:00:00" : value);
  if (Number.isNaN(d.getTime())) return String(value);
  return new Intl.DateTimeFormat(locale(), { day: "numeric", month: "short", year: "numeric" }).format(d);
}

export function fmtTime(date) {
  return new Intl.DateTimeFormat(locale(), { hour: "2-digit", minute: "2-digit" }).format(date);
}
