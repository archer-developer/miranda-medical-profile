// Documents screen: every document in the caller's medical card, newest
// medical event first (the card sorts), each with Open (the browser's own
// viewer, in a new tab) and Download. Both are plain links to
// /api/documents/file/{fileId}: the session cookie authorises them and the
// browser streams the bytes — no blob handling in JS, nothing cached.
import * as api from "../api.js";
import { t, fmtDate } from "../i18n.js";
import { el, stateBlock, button } from "../dom.js";

let container = null;
let docs = null;
let loadError = null;

function link(label, href, opts) {
  const a = el(
    "a",
    "inline-flex min-h-11 flex-1 items-center justify-center rounded-xl border border-(--color-border-strong) px-3 text-sm font-medium text-(--color-text) transition-colors hover:bg-(--color-surface-2)/60 focus-visible:outline-none",
    label,
  );
  a.href = href;
  if (opts?.newTab) {
    a.target = "_blank";
    a.rel = "noopener";
  }
  if (opts?.download) a.setAttribute("download", "");
  return a;
}

function item(d) {
  const typeKey = "doctype_" + d.documentType;
  const typeLabel = d.documentType && t(typeKey) !== typeKey ? t(typeKey) : "";
  const meta = [typeLabel, d.documentDate ? fmtDate(d.documentDate) : ""].filter(Boolean);
  const base = "/api/documents/file/" + encodeURIComponent(d.fileId || "");
  const actions = d.fileId
    ? el("div", "mt-3 flex gap-2", [
        link(t("document_open"), base + "?disposition=inline", { newTab: true }),
        link(t("document_download"), base, { download: true }),
      ])
    : null;
  return el("li", "rounded-2xl border border-(--color-border) bg-(--color-surface)/60 p-4", [
    el("p", "text-sm font-semibold text-(--color-text) break-words", d.title || t("document_untitled")),
    meta.length ? el("p", "mt-0.5 text-xs text-(--color-text-muted)", meta.join(" · ")) : null,
    d.uploadedAt ? el("p", "mt-0.5 text-xs text-(--color-text-faint)", t("document_uploaded", fmtDate(d.uploadedAt))) : null,
    actions,
  ]);
}

function render() {
  if (!container) return;
  container.replaceChildren();
  if (loadError) {
    const noAccess = loadError.code === "NO_ACCESS";
    container.append(
      stateBlock(
        noAccess ? t("no_access_title") : t("load_failed"),
        noAccess ? t("no_access_hint") : "",
        noAccess ? null : button(t("retry_button"), load, true),
      ),
    );
    return;
  }
  if (!docs) return;
  const list = docs.documents || [];
  if (list.length === 0) {
    container.append(stateBlock(t("documents_empty_title"), t("documents_empty_hint")));
    return;
  }
  const ul = el("ul", "space-y-3");
  for (const d of list) ul.append(item(d));
  container.append(el("div", "mx-auto max-w-2xl space-y-3 p-4", [el("p", "text-xs text-(--color-text-faint)", t("documents_count", list.length)), ul]));
}

export async function load() {
  loadError = null;
  try {
    docs = await api.get("/api/documents");
  } catch (err) {
    if (err.status === 401) return;
    loadError = err;
  }
  render();
}

export const refresh = load;

export function mount(node) {
  container = node;
  docs = null;
  loadError = null;
  load();
  window.addEventListener("profile:lang", render);
}

export function unmount() {
  window.removeEventListener("profile:lang", render);
  container = null;
}
