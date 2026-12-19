// Profile screen (home): the card's medical.profile snapshot, structured by
// section. Content passes through in the card's own words (the UI localises
// labels, never medical content); sections the card adds later are ignored
// until a renderer exists, empty ones are skipped.
import * as api from "../api.js";
import { t, fmtDate, fmtTime } from "../i18n.js";
import { el, card, muted, stateBlock, button } from "../dom.js";

let container = null;
let data = null;
let loadError = null;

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

function section(key, items, renderItem) {
  if (!items || items.length === 0) return null;
  const list = el("ul", "mt-1 divide-y divide-(--color-border)");
  for (const it of items) list.append(renderItem(it));
  return card([el("h2", "text-sm font-semibold uppercase tracking-wide text-(--color-text-muted)", t("section_" + key)), list]);
}

const join = (...parts) => parts.filter(Boolean).join(" · ");

function diagnosis(d) {
  return row(d.name, d.diagnosedAt ? fmtDate(d.diagnosedAt) : "", d.overdue ? badge(t("overdue_badge"), true) : d.code ? badge(d.code) : null);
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

// Lab results arrive flat; group by source document so "Protein" in a blood
// panel and in a urine panel never read as the same line.
function labs(results) {
  if (!results || results.length === 0) return null;
  const groups = new Map();
  for (const r of results) {
    const key = r.documentSource || "";
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(r);
  }
  const body = el("div", "mt-1 space-y-3");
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
  return card([el("h2", "text-sm font-semibold uppercase tracking-wide text-(--color-text-muted)", t("section_latestLabResults")), body]);
}

function vitals(v) {
  const meta = join(v.date && fmtDate(v.date), v.source === "self_reported" ? t("self_reported") : v.documentSource);
  return row(v.name, meta, el("span", "shrink-0 text-sm font-semibold tabular-nums text-(--color-text)", v.value));
}

function nutrition(n) {
  if (!n || ((n.restrictions || []).length === 0 && (n.recommendations || []).length === 0)) return null;
  const body = el("div", "mt-1 space-y-3");
  for (const [key, notes] of [["nutrition_restrictions", n.restrictions], ["nutrition_recommendations", n.recommendations]]) {
    if (!notes || notes.length === 0) continue;
    const list = el("ul", "divide-y divide-(--color-border)");
    for (const note of notes) list.append(row(note.text, note.reason));
    body.append(el("h3", "text-xs font-medium text-(--color-text-faint)", t(key)), list);
  }
  return card([el("h2", "text-sm font-semibold uppercase tracking-wide text-(--color-text-muted)", t("section_nutritionGuidance")), body]);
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
  const blocks = [
    section("activeDiagnoses", p.activeDiagnoses, diagnosis),
    section("chronicConditions", p.chronicConditions, diagnosis),
    section("activeMedications", p.activeMedications, medication),
    section("allergies", p.allergies, allergy),
    labs(p.latestLabResults),
    section("latestVitalSigns", p.latestVitalSigns, vitals),
    section("vaccinations", p.vaccinations, procedure),
    section("surgeries", p.surgeries, procedure),
    nutrition(p.nutritionGuidance),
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
    data = await api.get("/api/profile");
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
