// The browser's only door to the backend: JSON in, the global progress bar,
// request coalescing (identical concurrent GETs share one request) and the
// error semantics as events:
//   401            → "profile:unauthorized" (re-login overlay)
//   502            → "profile:upstream" down/up (offline/upstream banner)
// The login page does NOT import this module: its own 401s (wrong
// password) must stay on the page, miranda's auth-fetch split.

let inFlight = 0;
const pending = new Map(); // method+url → promise

export class ApiError extends Error {
  constructor(status, code, message) {
    super(message || code);
    this.status = status;
    this.code = code;
  }
}

function progressBar(delta) {
  inFlight += delta;
  const bar = document.getElementById("progress-bar");
  if (!bar) return;
  bar.classList.toggle("scale-x-100", inFlight > 0);
  bar.classList.toggle("scale-x-0", inFlight <= 0);
}

export function request(method, path, { body } = {}) {
  const key = `${method} ${path}`;
  if (method === "GET" && pending.has(key)) return pending.get(key);

  progressBar(1);
  const promise = (async () => {
    let res;
    try {
      res = await fetch(path, {
        method,
        headers: body !== undefined ? { "Content-Type": "application/json" } : {},
        body: body === undefined ? undefined : JSON.stringify(body),
      });
    } catch {
      // Network failure (offline): shaped like an upstream outage.
      throw new ApiError(0, "NETWORK", "offline");
    } finally {
      progressBar(-1);
      pending.delete(key);
    }

    if (res.status === 401) {
      window.dispatchEvent(new CustomEvent("profile:unauthorized"));
      throw new ApiError(401, "UNAUTHENTICATED", "sign in required");
    }

    let data = null;
    const text = await res.text();
    if (text) {
      try {
        data = JSON.parse(text);
      } catch {
        data = null;
      }
    }

    if (!res.ok) {
      const e = data?.error || {};
      if (res.status === 502) {
        window.dispatchEvent(new CustomEvent("profile:upstream", { detail: { down: true, code: e.code } }));
      }
      throw new ApiError(res.status, e.code || "HTTP_" + res.status, e.message);
    }
    window.dispatchEvent(new CustomEvent("profile:upstream", { detail: { down: false } }));
    return data;
  })();

  pending.set(key, promise);
  promise.catch(() => {}); // unhandled-rejection guard
  return promise;
}

export const get = (path) => request("GET", path);
export const post = (path, body) => request("POST", path, { body });
