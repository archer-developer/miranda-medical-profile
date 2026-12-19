// Minimal hash router — Miranda's mechanism (spec Path D): #/ main,
// #/day, #/card, #/settings (not a tab); an unknown hash falls back to the
// default. Screens mount into #app; sheets/dialogs/toasts live outside it
// (§7.1), so a tab switch never unmounts them.
const routes = new Map();
let current = null;
let previous = null;
let defaultRoute = "#/";
const listeners = new Set();

export function register(hash, screen) {
  routes.set(hash, screen);
}

export function setDefault(hash) {
  defaultRoute = hash;
}

export function currentHash() {
  return current || defaultRoute;
}

/** The hash before the last navigation — Settings returns here after a
 *  child switch (§8). */
export function previousHash() {
  return previous;
}

export function onChange(fn) {
  listeners.add(fn);
}

function resolve() {
  const hash = location.hash || defaultRoute;
  return routes.has(hash) ? hash : defaultRoute;
}

function render() {
  const hash = resolve();
  if (hash === current) return;

  const container = document.getElementById("app");
  const prev = routes.get(current);
  if (prev && prev.unmount) prev.unmount();

  previous = current;
  current = hash;
  container.innerHTML = "";
  const screen = routes.get(hash);
  if (screen) screen.mount(container);

  container.classList.remove("animate-fade-in");
  void container.offsetWidth; // restart the entrance animation
  container.classList.add("animate-fade-in");
  container.focus({ preventScroll: true });

  // Active tab state; Settings keeps the bar visible with no tab active.
  document.querySelectorAll("[data-nav-link]").forEach((el) => {
    const active = el.getAttribute("href") === hash;
    el.classList.toggle("text-(--color-accent-emphasis)", active);
    el.classList.toggle("text-(--color-text-muted)", !active);
    if (active) {
      el.setAttribute("aria-current", "page");
    } else {
      el.removeAttribute("aria-current");
    }
  });

  for (const fn of listeners) fn(hash);
}

export function start() {
  window.addEventListener("hashchange", render);
  render();
}
