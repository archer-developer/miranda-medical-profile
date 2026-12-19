// "What does this lab parameter mean — in general and for me": a modal that
// asks the backend (→ card medical.ask) and shows a short answer. The call
// is an LLM agent loop and can take tens of seconds, hence the preloader.
// Answers are cached in memory per parameter+value+language (never in
// storage): reopening is instant and does not spend another model call, and
// closing the modal does not lose a request that is still running — the
// pending promise is cached too.

import * as api from "./api.js";
import { t, locale } from "./i18n.js";
import { el, iconEl, button } from "./dom.js";

const cache = new Map(); // key → Promise<string>

function request(r) {
  const key = [r.name, r.specimen, r.value, r.date, locale()].join("|");
  if (!cache.has(key)) {
    const p = api
      .post("/api/labs/explain", { ...r, lang: locale() })
      .then((res) => res.answer || "");
    // A failure must not be remembered, or "retry" would replay it.
    p.catch(() => cache.delete(key));
    cache.set(key, p);
  }
  return cache.get(key);
}

function spinner() {
  return el("div", "flex flex-col items-center gap-3 py-8 text-center", [
    el("div", "h-8 w-8 animate-spin rounded-full border-2 border-(--color-border-strong) border-t-(--color-accent-emphasis)"),
    el("p", "text-sm text-(--color-text-muted)", t("explain_loading")),
  ]);
}

// Medical text is data: paragraphs become <p> via textContent, never markup.
function paragraphs(text) {
  return el(
    "div",
    "space-y-3",
    text
      .split(/\n{2,}/)
      .map((p) => p.trim())
      .filter(Boolean)
      .map((p) => el("p", "text-sm leading-relaxed text-(--color-text) whitespace-pre-line break-words", p)),
  );
}

export function openExplain(r) {
  const dialog = document.createElement("dialog");
  dialog.className =
    "m-auto w-[min(32rem,calc(100vw-2rem))] max-h-[85vh] overflow-y-auto rounded-2xl border border-(--color-border) bg-(--color-surface) p-0 text-(--color-text) backdrop:bg-black/60";
  const body = el("div", "px-4 pb-4");

  const close = el("button", "inline-flex h-10 w-10 shrink-0 items-center justify-center rounded-lg text-(--color-text-muted) hover:bg-(--color-surface-2) focus-visible:outline-none");
  close.type = "button";
  close.setAttribute("aria-label", t("close_button"));
  close.append(iconEl("close", "h-5 w-5"));
  close.addEventListener("click", () => dialog.close());

  const meta = [r.specimen, r.value, r.date].filter(Boolean).join(" · ");
  dialog.append(
    el("div", "flex items-start gap-2 px-4 pt-3", [
      el("div", "min-w-0 flex-1 pt-1.5", [
        el("h2", "text-base font-semibold break-words", r.name),
        meta ? el("p", "mt-0.5 text-xs text-(--color-text-muted) break-words", meta) : null,
      ]),
      close,
    ]),
    body,
  );
  dialog.addEventListener("close", () => dialog.remove());
  dialog.addEventListener("click", (e) => {
    if (e.target === dialog) dialog.close(); // backdrop tap
  });

  function load() {
    body.replaceChildren(spinner());
    request(r).then(
      (answer) => {
        if (!dialog.isConnected) return;
        body.replaceChildren(
          answer ? paragraphs(answer) : el("p", "text-sm text-(--color-text-muted)", t("explain_empty")),
          el("p", "mt-4 text-xs text-(--color-text-faint)", t("explain_disclaimer")),
        );
      },
      (err) => {
        if (!dialog.isConnected) return;
        const msg = err?.status === 403 ? t("explain_no_access") : t("explain_error");
        body.replaceChildren(el("p", "py-4 text-sm text-(--color-danger-text)", msg), button(t("retry_button"), load));
      },
    );
  }

  document.body.append(dialog);
  dialog.showModal();
  load();
}
