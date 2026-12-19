// WebAuthn glue for the terminal's verify-only login (spec §3.2 rev 3,
// S-2): discoverable ceremony against /api/auth/webauthn/begin|finish,
// which relay miranda-auth. The PWA MUST NOT request the PRF extension —
// no extensions.prf anywhere in navigator.credentials.get(). Byte fields
// travel as base64url; navigator.credentials needs ArrayBuffers.

function base64urlToBuffer(b64url) {
  const padded = b64url + "=".repeat((4 - (b64url.length % 4)) % 4);
  const base64 = padded.replace(/-/g, "+").replace(/_/g, "/");
  const raw = atob(base64);
  const bytes = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) bytes[i] = raw.charCodeAt(i);
  return bytes.buffer;
}

function bufferToBase64url(buffer) {
  const bytes = new Uint8Array(buffer);
  let str = "";
  for (const b of bytes) str += String.fromCharCode(b);
  return btoa(str).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function prepareRequestOptions(publicKey) {
  publicKey.challenge = base64urlToBuffer(publicKey.challenge);
  if (publicKey.allowCredentials) {
    publicKey.allowCredentials = publicKey.allowCredentials.map((c) => ({ ...c, id: base64urlToBuffer(c.id) }));
  }
  // No PRF: this client never unlocks keys (key_release: false).
  return publicKey;
}

function credentialToJSON(credential) {
  const response = credential.response;
  const out = {
    id: credential.id,
    rawId: bufferToBase64url(credential.rawId),
    type: credential.type,
    clientExtensionResults: {},
    response: {
      authenticatorData: bufferToBase64url(response.authenticatorData),
      clientDataJSON: bufferToBase64url(response.clientDataJSON),
      signature: bufferToBase64url(response.signature),
    },
  };
  if (response.userHandle) out.response.userHandle = bufferToBase64url(response.userHandle);
  return out;
}

export function isSupported() {
  return typeof window.PublicKeyCredential !== "undefined";
}

const LOGIN_METHOD_KEY = "medical-profile-last-login-method";

export function getLastLoginMethod() {
  try {
    return localStorage.getItem(LOGIN_METHOD_KEY);
  } catch {
    return null;
  }
}

function setLastLoginMethod(method) {
  try {
    localStorage.setItem(LOGIN_METHOD_KEY, method);
  } catch {
    /* best-effort UX hint */
  }
}

export const rememberPasskeyLogin = () => setLastLoginMethod("passkey");
export const rememberPasswordLogin = () => setLastLoginMethod("password");

function httpError(message, status, code) {
  const err = new Error(`${message}: ${status}`);
  err.status = status;
  err.code = code;
  return err;
}

async function errorOf(res, fallback) {
  let code;
  try {
    code = (await res.json())?.error?.code;
  } catch {
    /* non-JSON body */
  }
  return httpError(fallback, res.status, code);
}

/** Discoverable passkey login. Resolves to {user}; rejects with an Error
 *  carrying .status and .code for the login page's mapping (S-73). */
export async function loginWithPasskey() {
  const beginRes = await fetch("/api/auth/webauthn/begin", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: "{}",
  });
  if (!beginRes.ok) throw await errorOf(beginRes, "begin failed");
  const { challenge_id, public_key_options } = await beginRes.json();
  // miranda-auth nests the browser options under publicKey inside
  // public_key_options; accept both the nested and a flat shape.
  const publicKey = public_key_options.publicKey || public_key_options;
  prepareRequestOptions(publicKey);

  const credential = await navigator.credentials.get({ publicKey });

  const finishRes = await fetch("/api/auth/webauthn/finish", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ challenge_id, credential: credentialToJSON(credential) }),
  });
  if (!finishRes.ok) throw await errorOf(finishRes, "login failed");
  rememberPasskeyLogin();
  return finishRes.json();
}

/** Password login through the JSON relay. Resolves to {user}. */
export async function loginWithPassword(username, password) {
  const res = await fetch("/api/auth/password", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ username, password }),
  });
  if (!res.ok) {
    const err = await errorOf(res, "login failed");
    if (err.code === "RATE_LIMITED") {
      err.retryAfter = Number(res.headers.get("Retry-After") || 0);
    }
    throw err;
  }
  rememberPasswordLogin();
  return res.json();
}
