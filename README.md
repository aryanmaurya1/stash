# Stash

<p align="left">
  <img src="web/public/icon.svg" alt="Stash Vault Icon" width="64" height="64">
</p>

Self-hosted, single-user encrypted vault for **snippets**, **Markdown notes**, **masked secrets**, and **files/folders** that you can reach from any device. Built with Go, pure-Go SQLite, and an embedded mobile-first Svelte 5 + Vite + TypeScript frontend — zero external CDN assets, single static binary.

## Features
- **Encrypted at rest:** Text items, files, titles, filenames, tags, and session labels are encrypted with **AES-256-GCM** using HKDF-SHA256 derived keys and per-item/per-blob AAD. Uploads are encrypted as they arrive and never written to disk in plain text. Item types, sizes, and timestamps are not encrypted. Files are stream-encrypted in 64 KiB chunks (`STSH1`), supporting HTTP `Range` seeking and random-offset `ReadAt` in constant memory; truncated files are detected and refused. A text item that can no longer be decrypted is marked as damaged and can be deleted; the rest of the vault keeps working.
- **Masked secrets & auto-hide:** Secret items are never embedded in the feed HTML DOM; plaintext is fetched on demand (`GET /api/items/{id}/body`) only when revealed/copied (burn-after-read items require `POST`, so a link on another site cannot destroy them), and revealed secrets automatically re-mask after 30 seconds or when switching browser tabs.
- **Lifecycle controls (TTL & Burn-after-reading):** Optional auto-expiration presets (`15m`, `1h`, `24h`, `7d`) with background and on-access purging of expired rows, encrypted blobs, and thumbnails, plus **Burn-on-first-read** self-destruct mode.
- **Search, filters & views:** Search titles, filenames, and tags; filter by type or smart file section (images, docs, media, archives); pin items to the top; switch between a card and a table view and between dark and light mode. Shortcuts: `/` focuses search, `N` opens a new entry, `Ctrl+Enter` saves, `Esc` closes a dialog. Closing the composer keeps your draft until you save or discard it, log out, or leave the page, and a draft or an open edit survives an expired session.
- **Tags, sorting & interactive Markdown checklists:** Organize items with `#tags`, sort by newest/updated/oldest/size/title, preview GFM Markdown live while writing/editing, copy individual code blocks, and toggle `- [ ]` task checkboxes directly in rendered notes.
- **Light listing:** The feed loads 50 items at a time and decrypts only their text. Search does not look inside the text. Notes and snippets over 4 KB are listed as a short preview and load in full when expanded, copied, or edited.
- **Fast media, PDF, code & `.zip` archive previews:** Images render encrypted-at-rest JPEG thumbnails (`GET /api/items/{id}/thumb`) and open in an in-app `<dialog>` lightbox. Audio, video, inline PDFs, 50+ source/config formats (`Dockerfile`, `.go`, `.py`, `.ts`, `.sql`, `.yaml`, `.env`, etc.), and encrypted `.zip` archives (browsable file tree with single-entry downloads) preview directly in the feed.
- **Files, folders, multi-file bundle cards & clipboard paste:** Drag-and-drop files or folders anywhere on the page, upload multiple files together into a single bundle card (with image gallery, per-file preview/download, and one-click `.zip` download), or press `Ctrl+V` to paste screenshots.
- **QR code transfer & bot-safe share links:** Pure-Go SVG QR code modal for instant monitor-to-phone scanning, plus share links limited by time (15 minutes to 7 days) and views (single-use by default) (`/s/{token}`, 128-bit random tokens stored only as keyed hashes) protected against chat link-preview bots. A single-use link is spent once its download starts; if that download is interrupted, a burn-after-read item stays in your vault so you can share it again.
- **PWA Web Share Target:** Share text, links, or photos/files straight from mobile apps via the PWA OS share sheet. Stash tells you if something did not fit in the upload limit. If you are signed out, shared text waits until you sign in; shared files have to be shared again.
- **Vault status, sessions & encrypted backup:** Inspect storage usage, view/revoke active device sessions and public share links, and download atomic encrypted `.zip` backups (`VACUUM INTO` snapshot + encrypted blobs). If a file cannot be read, the download fails instead of leaving it out.
- **Authentication & security:**
  - Salted PBKDF2-SHA256 (`600,000` iterations) with constant-time verification.
  - Server-side revocable sessions stored in SQLite (`HttpOnly`, `SameSite=Lax`, `Secure` over HTTPS) that expire after 7 days. Changing the username or password signs out every device on the next start.
  - Fail-closed CSRF origin/scheme validation (`Sec-Fetch-Site`, `Origin`, `Referer`).
  - Per-client rate limiting of logins (10 failures per 15 minutes) and unknown share tokens (60 per 15 minutes), counting IPv6 clients by `/64`, with trusted reverse-proxy support (`STASH_TRUSTED_PROXY`).
  - Strict security headers (`CSP`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Cache-Control: no-store`) and explicit MIME allowlists on previews.
- **Automatic legacy migration:** On startup, any pre-HKDF items or blobs are automatically decrypted, re-encrypted in the current format, and old blob files are deleted. Titles, filenames, tags, and session labels stored in plain text by earlier versions are encrypted too. Older versions cannot read an upgraded vault, so back up before updating.

## Quick Start

You need Go 1.27.5+ and Node.js 22+. Build the frontend first; it is embedded into the Go binary, which does not compile without it:
```bash
npm --prefix web ci
npm --prefix web run build
```
Then edit [scripts/run.ps1](scripts/run.ps1) (Windows) or [scripts/run.sh](scripts/run.sh) (Linux/macOS), replace the `<...>` placeholders (placeholder values are rejected at startup), run it, and open http://127.0.0.1:8080. Git tracks both scripts, so do not commit them with your real secret or password filled in. You can also set the variables below yourself and run `go run .`.

### Environment Variables

| Variable | Required | Default | Purpose |
|---|---|---|---|
| `STASH_SECRET` | yes | — | Random master secret (`openssl rand -hex 32`) for encryption and session signing. New vaults need at least 32 characters. Losing it makes stored data unrecoverable; to replace it, see [Changing the master secret](#changing-the-master-secret). |
| `STASH_PASSWORD` | one of | — | Login password (placeholder `<...>` values are rejected). |
| `STASH_PASSWORD_HASH` | one of | — | Pre-computed PBKDF2-SHA256 hash (`pbkdf2$...`); used instead of `STASH_PASSWORD`. |
| `STASH_USER` | no | `admin` | Login username. |
| `STASH_ADDR` | no | `127.0.0.1:8080` | Listen address (`0.0.0.0:8080` only on a trusted LAN). |
| `STASH_DATA` | no | `data` | Data directory: `stash.db` (`0600`), encrypted `blobs/`, uploads in progress in `incoming/` (also encrypted), and `stash.lock`. Only one Stash process can use it at a time. |
| `STASH_MAX_UPLOAD_MB` | no | `100` | Maximum size (positive integer, in MiB) of an uploaded file, bundle, or folder. Behind a reverse proxy, its body limit applies too (`max_size` in [deploy/Caddyfile](deploy/Caddyfile)). An upload may take as long as it needs, but is stopped after 2 minutes without any data. |
| `STASH_TRUSTED_PROXY` | no | `127.0.0.1,::1` | Comma-separated trusted proxy IPs/CIDRs (or `none` to disable) for `X-Forwarded-For`, `Forwarded`, and `X-Forwarded-Proto`. Set this when running in [Docker](#docker). |
| `STASH_NEW_SECRET` | no | — | Only read by `stash rotate-secret`: the replacement for `STASH_SECRET`. |

## Layout
```
main.go                  entrypoint: starts the HTTP server, or runs `stash rotate-secret`
web/                     embedded Svelte 5 + Vite + TypeScript mobile-first frontend, icons & PWA manifest
  tests/                 unit tests and browser tests
internal/
  config/                environment variable loading & validation
  crypto/                HKDF-SHA256, AES-256-GCM (AAD + 64 KiB seekable/ReadAt streams), PBKDF2
  markdown/              safe Markdown rendering & task checkboxes
  media/                 pure-Go bilinear JPEG thumbnailer, safe preview MIME & smart file sections
  qr/                    pure-Go ISO/IEC 18004 SVG QR code encoder
  auth/                  login, revocable sessions, trusted proxy IP/HTTPS, rate limiting, CSRF
  store/                 SQLite models, items/bundles, encrypted blobs & metadata, uploads, sessions,
                         shares, backup, secret rotation
  server/                HTTP router, CSP/security middleware, streaming uploads, JSON API & SPA handlers
scripts/                 local run and VPS deploy scripts (bash & PowerShell)
deploy/                  systemd unit, Caddyfile (HTTPS + HSTS), env file template, and VPS install script
docs/                    original requirements and how they were implemented
re-design/               UI mockups and design prompts
```

## Build & Test
```bash
npm --prefix web ci
npm --prefix web run check
npm --prefix web test
npm --prefix web run build
go test -v ./...
go vet ./...
npm --prefix web run test:ui
```
The last command replays UI scenarios in headless Chrome or Chromium against a temporary vault. Set `CHROME` to the browser's path if it is not found. The two frontend test commands need Node.js 22.18 or newer.

## Docker
Put the secrets in a `.env` file, which git and the image build both ignore. Keep a copy of it: a container started with a different `STASH_SECRET` refuses to open the existing data.
```
STASH_SECRET=<output of openssl rand -hex 32>
STASH_PASSWORD=<your password>
```
```bash
docker build -t stash .
docker run -d -p 127.0.0.1:8080:8080 -v stash-data:/data \
  --env-file .env \
  -e STASH_TRUSTED_PROXY="172.17.0.1" \
  stash
```
`STASH_TRUSTED_PROXY` matters when an HTTPS reverse proxy on the host forwards to the container: Docker makes that traffic appear to come from the bridge gateway (`172.17.0.1` by default), not from loopback. Without it, all visitors share one login rate limit and the session cookie is not marked `Secure`. If the address is wrong, Stash logs `ignoring forwarding headers from untrusted proxy <ip>` with the one to use. For a proxy in another container, use that container's network range instead.

Only trust the gateway while the port is published on `127.0.0.1`, as above. If it is published on all interfaces, outside clients can appear as the gateway too and fake their address.

All data (see `STASH_DATA` above) lives in the `/data` volume.

## Deploy to a Debian VPS (systemd + Caddy)

Deployment templates live in [deploy/](deploy/). On your local machine, build and upload to a private staging directory:
```bash
npm --prefix web ci
npm --prefix web run check && npm --prefix web run build
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/stash-linux-amd64 .
ssh admin@vps "mkdir -p ~/.cache/stash-deploy && chmod 700 ~/.cache/stash-deploy"
scp dist/stash-linux-amd64 admin@vps:~/.cache/stash-deploy/stash
scp -r deploy admin@vps:~/
```
On the VPS (with your domain's DNS A record pointing to the VPS):
```bash
cd ~/deploy && chmod +x install.sh
./install.sh stash.example.com
```
`install.sh` installs Caddy if needed, **replaces `/etc/caddy/Caddyfile`**, and opens ports 22, 80, and 443 if `ufw` is present. On first run it generates a random `STASH_SECRET` in `/etc/stash.env` and exits without starting the service, so you can set `STASH_PASSWORD` (or `STASH_PASSWORD_HASH`):
```bash
sudo nano /etc/stash.env
sudo systemctl enable --now stash
sudo systemctl reload caddy
```

To push subsequent updates from Linux/macOS or Windows PowerShell:
```bash
./scripts/deploy.sh your-vps-domain
```
```powershell
.\scripts\deploy.ps1 -HostName your-vps-domain
```
Both log in as `admin` unless you pass `user@host`. `deploy.sh` also accepts an SSH key with `-i <key>`.

Back up `/var/lib/stash` and keep a secure copy of `STASH_SECRET` (stored data cannot be decrypted without it).

The deploy scripts update only the binary. To pick up changes to the systemd unit as well, copy the templates again with `scp -r deploy admin@vps:~/`, then on the VPS:
```bash
sudo install -m 644 ~/deploy/stash.service /etc/systemd/system/stash.service && sudo systemctl daemon-reload && sudo systemctl restart stash
```
Changes to `deploy/Caddyfile` have to be copied into `/etc/caddy/Caddyfile` by hand, followed by `sudo systemctl reload caddy`.

## Changing the master secret

If `STASH_SECRET` may have leaked, re-encrypt the vault under a new one. Editing the variable alone does not work: the server refuses to start with a secret that does not match its data.

`stash rotate-secret` reads the current secret from `STASH_SECRET` and the new one from `STASH_NEW_SECRET`. It needs the server stopped and enough free disk space for a second copy of your files. If it fails, the vault still opens with the old secret. It removes all share links and signs out every device.

On a systemd install:
1. Stop the server and make a backup copy: `sudo systemctl stop stash && sudo cp -a /var/lib/stash /var/lib/stash.before-rotation`
2. Add a line `STASH_NEW_SECRET=<output of openssl rand -hex 32>` to `/etc/stash.env`.
3. Re-encrypt:
   ```bash
   sudo systemd-run --wait --pipe --uid=stash -p EnvironmentFile=/etc/stash.env -E STASH_DATA=/var/lib/stash /usr/local/bin/stash rotate-secret
   ```
4. In `/etc/stash.env`, set `STASH_SECRET` to the new value and remove the `STASH_NEW_SECRET` line, then run `sudo systemctl start stash`.
5. Once everything opens, delete `/var/lib/stash.before-rotation` and older backups: they can still be read with the old secret.

With Docker, stop the container and run the command below. Then set `STASH_SECRET` in `.env` to the new value and recreate the container:
```bash
docker run --rm -v stash-data:/data --env-file .env -e STASH_NEW_SECRET="<new-secret>" stash rotate-secret
```
