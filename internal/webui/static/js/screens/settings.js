// Settings: update the app, language, theme, sign out. Everything here is
// device-level; nothing touches medical data.
import * as api from "../api.js";
import * as theme from "../theme.js";
import { t, locale, setLanguage } from "../i18n.js";
import { el, iconEl } from "../dom.js";

const LANGS = [
  ["ru", "Русский"],
  ["be", "Беларуская"],
  ["en", "English"],
];

let container = null;

function group(iconName, title, content) {
  const head = el("div", "mb-3 flex items-center gap-2.5", [
    (() => {
      const i = iconEl(iconName, "h-5 w-5");
      i.classList.add("text-(--color-accent-emphasis)");
      return i;
    })(),
    el("h2", "text-sm font-semibold text-(--color-text)", title),
  ]);
  return el("section", "rounded-2xl border border-(--color-border) bg-(--color-surface)/60 p-4", [head, content]);
}

function segmented(options, active, onPick) {
  const wrap = el("div", "grid gap-2", []);
  wrap.style.gridTemplateColumns = `repeat(${options.length}, minmax(0, 1fr))`;
  for (const [value, label] of options) {
    const on = value === active;
    const b = el(
      "button",
      "min-h-11 rounded-xl border px-3 text-sm font-medium transition-colors focus-visible:outline-none " +
        (on
          ? "border-(--color-accent-emphasis) bg-(--color-surface-2) text-(--color-accent-emphasis)"
          : "border-(--color-border-strong) text-(--color-text) hover:bg-(--color-surface-2)/60"),
      label,
    );
    b.type = "button";
    b.setAttribute("aria-pressed", String(on));
    b.addEventListener("click", () => onPick(value));
    wrap.append(b);
  }
  return wrap;
}

function render() {
  if (!container) return;
  container.replaceChildren();

  // Update: installed PWAs have no reload button and can resume a stale
  // shell. location.reload() is guaranteed fresh: the shell is served
  // no-store and sw.js caches nothing.
  const update = el("button",
    "flex min-h-11 w-full items-center justify-center gap-2 rounded-xl bg-(--color-accent) px-4 text-sm font-medium text-(--color-on-accent) transition-colors hover:bg-(--color-accent-hover) focus-visible:outline-none active:bg-(--color-accent-active)",
    [iconEl("refresh", "h-4 w-4"), el("span", "", t("settings_update_button"))]);
  update.type = "button";
  update.addEventListener("click", () => location.reload());

  const lang = segmented(LANGS, locale(), async (code) => {
    try {
      await setLanguage(code);
    } catch {
      /* the old language stays */
    }
  });

  const themeNow = theme.currentTheme();
  const themes = segmented([["light", t("theme_light")], ["dark", t("theme_dark")]], themeNow, (value) => {
    theme.applyTheme(value);
    render();
  });

  const logout = el("button",
    "flex min-h-11 w-full items-center justify-center gap-2 rounded-xl border border-(--color-danger-border) px-4 text-sm font-medium text-(--color-danger-text) transition-colors hover:bg-(--color-danger-bg) focus-visible:outline-none",
    [iconEl("log-out", "h-4 w-4"), el("span", "", t("logout_button"))]);
  logout.type = "button";
  logout.addEventListener("click", async () => {
    logout.disabled = true;
    try {
      await api.post("/api/auth/logout", {});
    } catch {
      // An outage keeps the cookie (family semantics); the user can retry.
      logout.disabled = false;
      return;
    }
    location.href = "/login";
  });

  container.append(
    el("div", "mx-auto max-w-2xl space-y-3 p-4", [
      group("refresh", t("settings_update"), el("div", "space-y-2", [
        el("p", "text-sm text-(--color-text-muted)", t("settings_update_hint")),
        update,
        el("p", "text-xs text-(--color-text-faint)", t("settings_version") + ": " + (window.PROFILE_VERSION || "—")),
      ])),
      group("globe", t("settings_language"), lang),
      group("palette", t("settings_theme"), themes),
      logout,
    ]),
  );
}

export const refresh = async () => {};

export function mount(node) {
  container = node;
  render();
  window.addEventListener("profile:lang", render);
}

export function unmount() {
  window.removeEventListener("profile:lang", render);
  container = null;
}
