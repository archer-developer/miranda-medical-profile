// PWA install banner + service-worker registration (Miranda's mechanism,
// spec §7.7). Chrome/Edge fire beforeinstallprompt — captured early in
// index.html's <head> so it isn't missed before this deferred module runs.
// iOS never fires it: there the banner shows the manual Share → Add to
// Home Screen instruction instead of an install button. Already-installed
// (standalone) sessions never see the banner.
import { t } from "./i18n.js";

let deferredPrompt = window._pwaPrompt ?? null;

const banner = document.getElementById("pwa-install-banner");
const installBtn = document.getElementById("pwa-install-btn");
const textEl = document.getElementById("pwa-banner-text");

function isStandalone() {
  return window.matchMedia("(display-mode: standalone)").matches || navigator.standalone === true;
}

function isIOS() {
  return /iphone|ipad|ipod/i.test(navigator.userAgent) ||
    (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
}

function showBanner() {
  if (banner && !isStandalone()) banner.hidden = false;
}

function hideBanner() {
  if (banner) banner.hidden = true;
}

if (isIOS() && !isStandalone()) {
  // Manual install path: swap the text (and its data-i18n key so a
  // language change keeps the instruction) and hide the prompt button.
  if (textEl) {
    textEl.dataset.i18n = "pwa_ios_instruction";
    textEl.textContent = t("pwa_ios_instruction");
  }
  if (installBtn) installBtn.hidden = true;
  showBanner();
} else if (deferredPrompt) {
  showBanner();
}

window.addEventListener("beforeinstallprompt", (e) => {
  e.preventDefault();
  deferredPrompt = e;
  showBanner();
});

window.addEventListener("appinstalled", () => {
  deferredPrompt = null;
  hideBanner();
});

installBtn?.addEventListener("click", async () => {
  if (!deferredPrompt) return;
  deferredPrompt.prompt();
  await deferredPrompt.userChoice;
  deferredPrompt = null;
  hideBanner();
});

document.getElementById("pwa-install-dismiss")?.addEventListener("click", hideBanner);

// Register the service worker. Served at /sw.js (root scope), network-only.
if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js").catch((err) => {
    console.warn("medical-profile: SW registration failed:", err);
  });
}
