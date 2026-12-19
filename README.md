# Miranda Medical Profile

**Your own medical record in your pocket: current diagnoses, medications, allergies and the latest lab results — structured, searchable, and with every original document one tap away.**

This is a module of [Miranda](https://github.com/archer-developer/miranda) — a home voice assistant. Miranda can answer health questions by voice, but sometimes you just need to *look*: what am I taking right now, what was my last cholesterol, where is that discharge summary. The Medical Profile is that view — an installable phone app (PWA) with a Go backend. It keeps no data of its own: everything comes from [Miranda Medical Card](https://github.com/archer-developer/miranda-medical-card), the family health record, which builds your profile automatically from the documents you upload.

```
   Documents uploaded              The medical card              Medical Profile
   to the medical card   ───▶   extracts, normalises,   ───▶   BFF + PWA on your phone
   (PDFs, scans, reports)       builds your profile            profile + original files
```

**Status: live** — deployed 2026-12-19 at `medical-profile.<MIRANDA_HOST>`.

You only ever see **your own** record. Signing in decides whose data is shown; nothing in the app lets you pick another person.

---

## What it can do

### 🩺 Your profile, structured and collapsed
The home screen is a set of collapsible blocks, all closed until you open them, each with an icon and a count: vital signs, nutrition guidance, active diagnoses, medications, surgeries, chronic conditions, allergies, lab results and vaccinations. What you open stays open while you use the app. Blood group and Rh appear with the vital signs, where you look for them.

### 🧪 Lab results by logical group, with search
Results are grouped the way you think about them — complete blood count, blood chemistry, lipid profile, glucose and HbA1c, urinalysis, infections (HIV, hepatitis, …), smears and cultures, coagulation, hormones. One result can sit in several groups (total cholesterol is both chemistry and lipid profile). Type in the search box to find a parameter by name; matching groups open by themselves. Each row shows the value, the date and which document it came from, with a link that opens that document.

### 💡 "What does this mean for me?"
The info icon next to a parameter opens a short explanation: what the parameter is in general, and what your latest value means in the context of your own record (earlier values, diagnoses, medications). It is written by the medical card's assistant from your data while a loader is shown (it can take up to a minute), never recommends medications or doses, and does not replace a doctor.

### 📄 Back to the source
A diagnosis carries a small document icon: one tap opens the original document it was taken from, so you can check the wording yourself.

### 🗂 All your documents
The Documents screen lists everything uploaded to your card — newest medical event first, with type, date and upload time. **Open** shows the file in your browser's own viewer (PDF, photos, plain text); **Download** saves the original. Anything that is not a safe viewable type is download-only, and documents are never cached by the app.

### ⚙️ Settings
Update the app (a force refresh for installed apps that resume a stale version), language (Russian, Belarusian, English), light or dark theme (the quick toggle stays in the top bar), and sign out.

### 🔐 Grown-up login, vault-grade privacy
Sign in with a passkey (Face ID / fingerprint) or a password — one method at a time, with a toggle between them. The browser never talks to the auth service or the medical card directly: the backend holds the only tokens, and the app stores no medical data at all. Your record stays in the medical card on your own server. Showing your record involves no AI — the only generated text is the optional parameter explanation.

### 📲 Installs like an app
Add it to the home screen and it runs full-screen like a native app; an install banner explains how (on iOS — Share → Add to Home Screen).

---

## How it works

The backend (BFF) holds the only secrets: its `miranda-auth` client token (verify-only, `key_release: false`) and its **own** medical-card MCP token, restricted by the card to exactly four tools — `medical.profile`, `medical.list_documents`, `medical.download_file` and `medical.ask` (only for the parameter explanation; the language model runs inside the card, never here). The browser never talks to either upstream directly. The identity sent to the card is always the signed-in username, so the card answers about your data only; every file download is re-checked by the card for ownership.

Architecture, conventions and the full list of guarantees are in [`CLAUDE.md`](CLAUDE.md).

## Development

```bash
make tools   # goimports + golangci-lint + the Tailwind v4 standalone CLI (no Node)
make css     # regenerate internal/webui/static/css/styles.css after markup changes
make check   # fmt + lint + test -race — the quality gate
make run     # css + build + run (needs config/config.yaml and .env, see below)
```

`styles.css` is committed (go:embed needs it at build time); `bin/` is gitignored. `make build` and `make deploy` always rebuild the CSS first.

Local config: copy `config/config.yaml.dist` to `config/config.yaml` and set `public_origin`; copy `.env.example` to `.env` and fill both tokens. `GOPRIVATE=github.com/archer-developer/*` is required for the family's private modules; local multi-repo dev uses the workspace `go.work`.

## First deploy

1. Register client `medical-profile` in miranda-auth (`key_release: false`, `allowed_origins: [https://medical-profile.<MIRANDA_HOST>]`, and the same origin in `webauthn.rp_origins`). Put its token in `.env` as `MIRANDA_AUTH_CLIENT_TOKEN_MEDICAL_PROFILE`.
2. Add a token to the medical card's `auth.tokens[]` with `allowed_tools: [medical.profile, medical.list_documents, medical.download_file, medical.ask]` and nothing else; put it in `.env` as `MEDICAL_CARD_MCP_TOKEN_MEDICAL_PROFILE`. The card must be recent enough to return `fileId` in `list_documents`, `documentId` on diagnoses and lab results, and `groups` on lab results.
3. Deploy-time identity check: every user's auth username must equal a medical-card `users[].id`. A mismatch shows the user "no access", indistinguishable from a real refusal.
4. On the host: copy `config/config.yaml.dist` → `config/config.yaml` (`http_addr: 127.0.0.1:8798`, `public_origin: https://medical-profile.<MIRANDA_HOST>`, `ca_cert` paths for the two upstreams) and create `.env`. Pick a free port first (`ss -ltn`); the default is not guaranteed free on every host.
5. Nginx and the certificate (manual; `deploy.sh` touches neither): let the proxy's port-80 server answer ACME challenges for `medical-profile.<MIRANDA_HOST>`, add the name to the existing certificate (passkeys and PWA install need a trusted one — self-signed is not enough), fill in `deploy/nginx/medical-profile.conf.example`, install it into the proxy's config directory, validate with `nginx -t` and reload.
6. `MIRANDA_DEPLOY_HOST=user@host ./scripts/deploy.sh` — builds CSS and a static linux/amd64 binary, installs a systemd `--user` unit, swaps the binary atomically, warns when linger is off and smoke-checks `/healthz`. Never touches host-side config/.env/data/logs.
7. Verify in a browser: sign in by passkey and by password, the profile shows your data, a document opens and downloads.

Host details are deliberately kept out of this repository.

## License

PolyForm Noncommercial 1.0.0, as the rest of the family.
