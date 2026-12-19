// Tiny DOM builder for the screens. Medical content comes from documents and
// must never be parsed as HTML, so every text goes through textContent —
// the only markup path is iconEl below, fed by constant SVGs from icons.js.
import { icon } from "./icons.js";

/** A static icon from the shared set (trusted constant markup, never data). */
export function iconEl(name, className = "h-5 w-5") {
  const span = document.createElement("span");
  span.className = "inline-flex shrink-0";
  span.innerHTML = icon(name, className);
  return span;
}

/** el("div", "class names", "text" | [children]) */
export function el(tag, className, content) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (typeof content === "string") node.textContent = content;
  else if (Array.isArray(content)) for (const c of content) if (c) node.append(c);
  return node;
}

export const card = (children) =>
  el("section", "rounded-2xl border border-(--color-border) bg-(--color-surface)/60 p-4", children);

export const muted = (text) => el("p", "text-xs text-(--color-text-faint)", text);

/** Full-width empty/error state with an optional action button. */
export function stateBlock(title, hint, action) {
  return el("div", "flex flex-col items-center gap-2 px-6 py-16 text-center", [
    el("p", "text-base font-semibold text-(--color-text)", title),
    hint ? el("p", "max-w-xs text-sm text-(--color-text-muted)", hint) : null,
    action || null,
  ]);
}

export function button(label, onClick, primary = false) {
  const b = el(
    "button",
    primary
      ? "inline-flex min-h-11 items-center justify-center rounded-xl bg-(--color-accent) px-4 text-sm font-medium text-(--color-on-accent) transition-colors hover:bg-(--color-accent-hover) focus-visible:outline-none active:bg-(--color-accent-active)"
      : "inline-flex min-h-11 items-center justify-center rounded-xl border border-(--color-border-strong) px-4 text-sm font-medium text-(--color-text) transition-colors hover:bg-(--color-surface-2)/60 focus-visible:outline-none",
    label,
  );
  b.type = "button";
  b.addEventListener("click", onClick);
  return b;
}
