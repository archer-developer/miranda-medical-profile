// SPA entrypoint: session bootstrap, header, banners, refresh and the hash
// router with the two screens (Profile, Documents). Native ES modules, no
// bundler. A thin client: no state beyond the screen in front of you.
import "./pwa.js";
import * as api from "./api.js";
import * as router from "./router.js";
import * as theme from "./theme.js";
import { t, applyShell } from "./i18n.js";
import * as profile from "./screens/profile.js";
import * as documents from "./screens/documents.js";
import * as settings from "./screens/settings.js";

const SCREENS = { "#/": profile, "#/documents": documents, "#/settings": settings };

let offline = !navigator.onLine;
let upstreamDown = false;

// --- banners: offline wins over upstream, never both ---

function syncBanners() {
  document.getElementById("banner-offline").hidden = !offline;
  document.getElementById("banner-upstream").hidden = offline || !upstreamDown;
}

window.addEventListener("offline", () => {
  offline = true;
  syncBanners();
});
window.addEventListener("online", () => {
  offline = false;
  syncBanners();
  refreshCurrent();
});
window.addEventListener("profile:upstream", (e) => {
  upstreamDown = !!e.detail?.down;
  document.getElementById("banner-upstream-text").textContent =
    e.detail?.code === "AUTH_UNAVAILABLE" ? t("banner_auth") : t("banner_upstream");
  syncBanners();
});
document.getElementById("banner-retry").addEventListener("click", () => refreshCurrent());
syncBanners();

// --- session expiry: nothing unsaved lives here, so just sign in again ---

window.addEventListener("profile:unauthorized", () => {
  location.href = "/login?expired=1";
});

// --- header ---

const refreshBtn = document.getElementById("refresh-btn");
async function refreshCurrent() {
  const screen = SCREENS[router.currentHash()];
  if (!screen) return;
  const spin = document.getElementById("refresh-icon");
  spin.classList.add("animate-spin-slow");
  refreshBtn.disabled = true;
  try {
    await screen.refresh();
  } finally {
    spin.classList.remove("animate-spin-slow");
    refreshBtn.disabled = false;
  }
}
refreshBtn.addEventListener("click", refreshCurrent);

theme.init(document.getElementById("theme-toggle"));

window.addEventListener("profile:lang", () => {
  applyShell();
  document.getElementById("refresh-btn").setAttribute("aria-label", t("refresh_button"));
  document.getElementById("settings-link").setAttribute("aria-label", t("settings_title"));
  document.title = t("app_name");
});

// --- boot ---

for (const [hash, screen] of Object.entries(SCREENS)) router.register(hash, screen);
router.setDefault("#/");

(async function boot() {
  try {
    const sess = await api.get("/api/session");
    const name = sess?.user?.full_name || sess?.user?.username || "";
    document.getElementById("header-user").textContent = name;
  } catch {
    /* 401 redirects via the event; other failures show per-screen */
  }
  router.start();
})();
