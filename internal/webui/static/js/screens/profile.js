// Profile screen (home): the card's medical.profile snapshot, structured by
// section. Content passes through in the card's own words (the UI localises
// labels, never medical content); sections the card adds later are ignored
// until a renderer exists, empty ones are skipped.
import * as api from "../api.js";
import { t, fmtDate, fmtTime } from "../i18n.js";
import { el, iconEl, muted, stateBlock, button } from "../dom.js";

let container = null;
let data = null;
let docsById = new Map(); // documentId → {fileId, title}, for source links
let loadError = null;
// Blocks start collapsed on every visit; what the user opens stays open
// across refreshes and language switches within the visit.
const openKeys = new Set();

const row = (title, meta, trailing) =>
  el("li", "flex items-start justify-between gap-3 py-2.5", [
    el("div", "min-w-0", [
      el("p", "text-sm font-medium text-(--color-text) break-words", title),
      meta ? el("p", "mt-0.5 text-xs text-(--color-text-muted) break-words", meta) : null,
    ]),
    trailing || null,
  ]);

const badge = (text, warn = false) =>
  el(
    "span",
    "shrink-0 rounded-full border px-2 py-0.5 text-xs font-medium " +
      (warn
        ? "border-(--color-danger-border) bg-(--color-danger-bg) text-(--color-danger-text)"
        : "border-(--color-border-strong) text-(--color-text-muted)"),
    text,
  );

const SECTION_ICONS = {
  latestVitalSigns: "heart-pulse",
  nutritionGuidance: "apple",
  activeDiagnoses: "stethoscope",
  activeMedications: "pill",
  surgeries: "scissors",
  chronicConditions: "activity",
  allergies: "alert-triangle",
  latestLabResults: "flask",
  vaccinations: "syringe",
};

/** A collapsible block: icon + title + count in the summary, content below.
 *  Collapsed by default; native <details> keeps it keyboard/AT friendly. */
function block(key, count, content) {
  const details = el("details", "group rounded-2xl border border-(--color-border) bg-(--color-surface)/60");
  details.open = openKeys.has(key);
  details.addEventListener("toggle", () => {
    if (details.open) openKeys.add(key);
    else openKeys.delete(key);
  });
  const chevron = iconEl("chevron-down", "h-5 w-5 transition-transform group-open:rotate-180");
  chevron.classList.add("text-(--color-text-faint)");
  const iconWrap = iconEl(SECTION_ICONS[key], "h-5 w-5");
  iconWrap.classList.add("text-(--color-accent-emphasis)");
  const summary = el("summary", "flex min-h-14 cursor-pointer list-none items-center gap-3 p-4 [&::-webkit-details-marker]:hidden focus-visible:outline-none", [
    iconWrap,
    el("h2", "min-w-0 flex-1 text-sm font-semibold text-(--color-text)", t("section_" + key)),
    count ? el("span", "rounded-full bg-(--color-surface-2) px-2 py-0.5 text-xs font-medium text-(--color-text-muted)", String(count)) : null,
    chevron,
  ]);
  details.append(summary, el("div", "px-4 pb-3", [content]));
  return details;
}

function section(key, items, renderItem) {
  if (!items || items.length === 0) return null;
  const list = el("ul", "divide-y divide-(--color-border)");
  for (const it of items) list.append(renderItem(it));
  return block(key, items.length, list);
}

const join = (...parts) => parts.filter(Boolean).join(" · ");

// Link to the document the diagnosis was taken from (opens the original in
// the browser's viewer). Shown only when the card sent a documentId and the
// document is in the user's list; a stored profile from before the field
// existed simply has no link until its next rebuild.
function sourceLink(documentId) {
  const doc = docsById.get(documentId);
  if (!doc || !doc.fileId) return null;
  const a = el("a", "inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-lg text-(--color-accent-emphasis) transition-colors hover:bg-(--color-surface-2) focus-visible:outline-none");
  a.href = "/api/documents/file/" + encodeURIComponent(doc.fileId) + "?disposition=inline";
  a.target = "_blank";
  a.rel = "noopener";
  const label = t("source_document", doc.title || t("document_untitled"));
  a.title = label;
  a.setAttribute("aria-label", label);
  a.append(iconEl("file", "h-5 w-5"));
  return a;
}

function diagnosis(d) {
  const trailing = el("div", "flex shrink-0 items-center gap-1", [
    d.overdue ? badge(t("overdue_badge"), true) : d.code ? badge(d.code) : null,
    d.documentId ? sourceLink(d.documentId) : null,
  ]);
  return row(d.name, d.diagnosedAt ? fmtDate(d.diagnosedAt) : "", trailing);
}

function medication(m) {
  return row(m.name, join(m.dose, m.frequency, m.startedAt && t("med_since", fmtDate(m.startedAt))));
}

function allergy(a) {
  return row(a.substance, a.reaction ? t("reaction", a.reaction) : "");
}

function procedure(p) {
  return row(p.name, p.performedAt ? fmtDate(p.performedAt) : "");
}

function labValue(r) {
  return r.qualitativeValue || join(String(r.value ?? ""), r.unit).replace(" · ", " ");
}

// Blood group lives in the card only as a qualitative lab result with a
// free-form indicator name (the vital-sign types are measurements). Showing
// it with the vitals is a display choice made here, by name — a heuristic on
// purpose: an unrecognised name just stays in the labs block.
const BLOOD_TYPE_NAME = /групп[аы]\s+крови|blood\s*(group|type)|\babo\b|резус|\brh\b/i;
function isBloodTypeResult(r) {
  return !!r.qualitativeValue && BLOOD_TYPE_NAME.test(r.name || "");
}

// Vitals block rows: the card's vital signs plus blood group / Rh promoted
// from the lab results.
function vitalItems(p) {
  const promoted = (p.latestLabResults || []).filter(isBloodTypeResult).map((r) => ({
    name: r.name,
    value: r.qualitativeValue,
    date: r.date,
    documentSource: r.documentSource,
  }));
  return [...(p.latestVitalSigns || []), ...promoted];
}

// Lab results arrive flat; group by source document so "Protein" in a blood
// panel and in a urine panel never read as the same line.
function labs(results) {
  results = (results || []).filter((r) => !isBloodTypeResult(r));
  if (results.length === 0) return null;
  const groups = new Map();
  for (const r of results) {
    const key = r.documentSource || "";
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(r);
  }
  const body = el("div", "space-y-3");
  for (const [source, items] of groups) {
    const list = el("ul", "divide-y divide-(--color-border)");
    for (const r of items) {
      list.append(
        row(
          r.specimen ? `${r.name} (${r.specimen})` : r.name,
          r.date ? fmtDate(r.date) : "",
          el("span", "shrink-0 text-sm font-semibold tabular-nums text-(--color-text)", labValue(r)),
        ),
      );
    }
    body.append(source ? el("h3", "mt-2 text-xs font-medium text-(--color-text-faint)", source) : null, list);
  }
  return block("latestLabResults", results.length, body);
}

function vitals(v) {
  const meta = join(v.date && fmtDate(v.date), v.source === "self_reported" ? t("self_reported") : v.documentSource);
  return row(v.name, meta, el("span", "shrink-0 text-sm font-semibold tabular-nums text-(--color-text)", v.value));
}

function nutrition(n) {
  if (!n || ((n.restrictions || []).length === 0 && (n.recommendations || []).length === 0)) return null;
  const body = el("div", "space-y-3");
  for (const [key, notes] of [["nutrition_restrictions", n.restrictions], ["nutrition_recommendations", n.recommendations]]) {
    if (!notes || notes.length === 0) continue;
    const list = el("ul", "divide-y divide-(--color-border)");
    for (const note of notes) list.append(row(note.text, note.reason));
    body.append(el("h3", "text-xs font-medium text-(--color-text-faint)", t(key)), list);
  }
  return block("nutritionGuidance", (n.restrictions || []).length + (n.recommendations || []).length, body);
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
  if (!data) return;
  const p = data.profile || {};
  // Order set by the owner: vitals, nutrition, active diagnoses, medications,
  // surgeries first; the rest follow.
  const blocks = [
    section("latestVitalSigns", vitalItems(p), vitals),
    nutrition(p.nutritionGuidance),
    section("activeDiagnoses", p.activeDiagnoses, diagnosis),
    section("activeMedications", p.activeMedications, medication),
    section("surgeries", p.surgeries, procedure),
    section("chronicConditions", p.chronicConditions, diagnosis),
    section("allergies", p.allergies, allergy),
    labs(p.latestLabResults),
    section("vaccinations", p.vaccinations, procedure),
  ].filter(Boolean);

  if (blocks.length === 0) {
    container.append(stateBlock(t("profile_empty_title"), t("profile_empty_hint")));
    return;
  }
  const wrap = el("div", "mx-auto max-w-2xl space-y-3 p-4", blocks);
  wrap.append(muted(t("updated_at", fmtTime(new Date(data.generatedAt)))));
  container.append(wrap);
}

export async function load() {
  loadError = null;
  try {
    const [profileRes, docsRes] = await Promise.all([
      api.get("/api/profile"),
      api.get("/api/documents").catch(() => null), // links are a bonus, never a blocker
    ]);
    data = profileRes;
    docsById = new Map((docsRes?.documents || []).map((d) => [d.documentId, { fileId: d.fileId, title: d.title }]));
  } catch (err) {
    if (err.status === 401) return; // the re-login overlay owns this
    loadError = err;
  }
  render();
}

export const refresh = load;

export function mount(node) {
  container = node;
  data = null;
  loadError = null;
  load();
  window.addEventListener("profile:lang", render);
}

export function unmount() {
  window.removeEventListener("profile:lang", render);
  container = null;
}
