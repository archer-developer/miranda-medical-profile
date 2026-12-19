# miranda-medical-profile — project notes for AI agents

A phone-first PWA + Go backend (BFF): a signed-in user sees **their own**
medical profile and documents from the Miranda medical card. A sibling of
`miranda-baby-terminal` (same architecture, same auth, same card client
pattern) but personal instead of a child's. Family-wide rules: the workspace
`STANDARDS.md` (synced copy in this repo) and `miranda-service-skeleton`'s
CLAUDE.md. Domain: `https://medical-profile.miranda.phoenixfw.net`.

**State:** deployed 2026-12-19 (host archer@miranda, nginx-proxy vhost
`medical-profile.miranda.phoenixfw.net`, port 8798). Login and both screens
await the owner's manual acceptance on a real account.

## Screens

- **Profile (home, `#/`)** — `GET /api/profile` → card `medical.profile`
  (`format: json`), rendered by section: diagnoses (active/chronic,
  `overdue` badge), medications, allergies, latest labs (collapsed logical groups from the card's `groups`, search by
  name, per-row source link and a "what does it mean" modal), vitals, vaccinations, surgeries, nutrition guidance. Unknown new
  sections are ignored by the UI until a renderer exists.
- **Documents (`#/documents`)** — `GET /api/documents` → `medical.list_documents`
  (each item carries `fileId`); Open / Download are plain links to
  `GET /api/documents/file/{fileId}[?disposition=inline]` → `medical.download_file`.

## Conventions

Workspace STANDARDS.md plus the skeleton's: comments carry reasoning; no
Docker/CGO; config defaults + partial merge + `validate()`; secrets only via
`*_env`; error wrapping `<package/function>: <what>: %w`; plain net/http +
ServeMux; manual wiring in `main.go`; testify only; `make check` before every
commit. Service-specific:

- **Identity is the backend's job.** `userId` sent to the card is always the
  miranda-auth-verified username; `subjectId` is **never** sent, so the card
  answers about the caller's own data only. Nothing in the request selects a
  person (tests pin this: `TestProfile_BindsIdentityToSessionUser`).
- **Thin client, no storage, no LLM of its own.** Nothing is persisted. The
  client-side allowlist in `internal/mcpclient` is `medical.profile`,
  `medical.list_documents`, `medical.download_file` and `medical.ask`; the card
  enforces the same list through the token's `allowed_tools`. `medical.ask` is
  used for exactly one thing — `POST /api/labs/explain` (`httpserver/explain.go`):
  the prompt is built server-side from the parameter name/value the browser
  displays (single-line, length-capped; the browser never sends a question or a
  person), every call gets its own throw-away `sessionId`, answers are cached
  only in browser memory. Timeout 120 s (agent loop). The service worker caches nothing;
  file responses are `private, no-store`.
- **Documents never run in our origin.** Inline view only for PDF/JPEG/PNG/GIF/
  WebP/plain text; everything else is an attachment. Non-PDF responses carry
  `CSP: sandbox` + `nosniff` (PDFs are exempt: Chrome's viewer refuses a
  sandboxed document).
- **Files via MCP, not `/files/{id}`.** `medical.download_file` re-checks
  ownership per call (card ADR 003 is still only a plan for the HTTP route) and
  works with a restricted token; the HTTP `/files` route is 403 for restricted
  tokens. The file travels base64 inside one MCP result, so the card's
  `files.max_size_bytes` (50 MB) bounds memory; downloads get a 90 s timeout.
  `fileId` comes from `list_documents` (added to the card for this service) —
  never parse it out of `fileUri`.
- **Verify-only auth client.** miranda-auth client `medical-profile` with
  `key_release: false` (logins verify credentials, never unlock keys; no WebAuthn
  PRF). Session cookie `medical_profile_session`, host-only.
- **Secrets never logged:** passwords, cookies, session and bearer tokens, WebAuthn
  bodies.
- **UI on the shared design system** (`../design-system`, tokens in
  `static/css/input.css`); strings en/be/ru in `internal/i18n/locales`, one source
  for templates and browser (default ru). Medical content is rendered with
  `textContent` only (`static/js/dom.js` has no innerHTML path).

## Architecture

```
Browser PWA ──HTTPS, cookie──▶ this backend ──HTTPS, client token──▶ miranda-auth
                                    └──HTTPS, own token, MCP──────▶ miranda-medical-card
```

- `cmd/miranda-medical-profile` — the only wiring point.
- `internal/config` — `public_origin` required; defaults `127.0.0.1:8798`.
- `internal/authclient`, `internal/envfile` — copied from baby-terminal as-is
  (auth relay with ≤60 s introspect cache; .env loader).
- `internal/mcpclient` — go-sdk Streamable client, 3-tool allowlist enforced
  before any network call, lazy reconnect (never replays), typed decode.
- `internal/httpserver` — login relays, session middleware, `/api/*` routes
  (`routes.go`), error mapping (USER_NOT_FOUND → 403 NO_ACCESS, FILE_NOT_FOUND →
  404, upstream down → 502, auth down → 502 AUTH_UNAVAILABLE, never 401).
- `internal/webui` — PWA shells + content-hashed static assets; vanilla ES
  modules (`app.js`, `api.js`, `router.js`, `screens/profile.js`,
  `screens/documents.js`); Tailwind v4 standalone CLI via `make css`
  (`styles.css` is committed for go:embed).

## Testing

```bash
make test    # go test ./... -race
make check   # fmt + lint + test — run before every commit
```

Upstream clients are tested against fakes of the auth and card contracts
(`httpserver/server_test.go`, `mcpclient/client_test.go` runs a real go-sdk
server). **Not covered:** the browser UI has no automated test — verify
screens by hand after UI changes.

## First deploy (done 2026-12-19; kept as the checklist for a rebuild)

1. Card: deploy the `fileId` addition to `list_documents` (miranda-medical-card).
2. miranda-auth: register client `medical-profile` (`key_release: false`) and put
   its token in the service's `.env` as `MIRANDA_AUTH_CLIENT_TOKEN_MEDICAL_PROFILE`.
3. Card `auth.tokens[]`: new token with `allowed_tools: [medical.profile,
   medical.list_documents, medical.download_file, medical.ask]`; `.env` var
   `MEDICAL_CARD_MCP_TOKEN_MEDICAL_PROFILE`.
4. Every user's auth username must equal a card `users[].id`.
5. Nginx vhost from `deploy/nginx/medical-profile.conf.example` for
   `medical-profile.<MIRANDA_HOST>` → `127.0.0.1:8798`.
6. Certificate: add the name to the `miranda.phoenixfw.net` Let's Encrypt cert
   (`certbot certonly --webroot --expand`) and to the :80 `server_name` in
   nginx `public.conf` first so the ACME challenge is served.
7. `MIRANDA_DEPLOY_HOST=… make deploy`.

Port 8798 (not 8797): 8797 on the host belongs to an unrelated bot outside the
family — check `ss -ltn` on the host before picking a port.

## What's deliberately not here

An LLM, any data storage, offline mode, uploads/edits (read-only), a child or
"other person" selector, push notifications, account management (stays in
Miranda's Profile).
