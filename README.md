# Stash

<p align="left">
  <img src="web/static/icon.svg" alt="Stash Vault Icon" width="64" height="64">
</p>

Self-hosted, single-user encrypted vault for **snippets**, **Markdown notes**, **masked secrets**, and **files/folders** that you can reach from any device. Built with Go, `html/template`, and pure-Go SQLite — zero JS frameworks, zero external CDN assets, single static binary.

## Features
- **Encrypted at rest:** Text items and file blobs are encrypted with **AES-256-GCM** using HKDF-SHA256 derived keys and per-item/per-blob AAD. Files are stream-encrypted in 64 KiB chunks (`STSH1`), supporting HTTP `Range` seeking and random-offset `ReadAt` in constant memory.
- **Masked secrets & auto-hide:** Secret items are never embedded in the feed HTML DOM; plaintext is fetched on demand (`GET /items/{id}/body`) only when revealed/copied, and revealed secrets automatically re-mask after 30 seconds or when switching browser tabs.
- **Lifecycle controls (TTL & Burn-after-reading):** Optional auto-expiration presets (`15m`, `1h`, `24h`, `7d`) with background and on-access purging of expired rows, encrypted blobs, and thumbnails, plus **Burn-on-first-read** self-destruct mode.
- **Tags, sorting & interactive Markdown checklists:** Organize items with `#tags`, sort by newest/updated/oldest/size/title, preview GFM Markdown live while writing/editing, copy individual code blocks, and toggle `- [ ]` task checkboxes directly in rendered notes.
- **Fast media, PDF, code & `.zip` archive previews:** Images render encrypted-at-rest JPEG thumbnails (`GET /items/{id}/thumb`) and open in an in-app `<dialog>` lightbox. Audio, video, inline PDFs, 50+ source/config formats (`Dockerfile`, `.go`, `.py`, `.ts`, `.sql`, `.yaml`, `.env`, etc.), and encrypted `.zip` archives (browsable file tree with single-entry downloads) preview directly in the feed.
- **Files, folders & clipboard image paste:** Drag-and-drop files or folders anywhere on the page, or press `Ctrl+V` to paste screenshots with inline thumbnail preview and rename before saving.
- **QR code transfer & bot-safe share links:** Pure-Go SVG QR code modal for instant monitor-to-phone scanning, plus time-limited / single-use capability links (`/s/{token}`) protected against chat link-preview bots.
- **Headless CLI push & PWA Web Share Target:** Push pipes or files from any terminal via `STASH_API_TOKEN` (`curl` or `stash -push`), or share text/links/photos straight from mobile apps via the PWA OS share sheet.
- **Vault status, sessions & encrypted backup:** Inspect storage usage, view/revoke active device sessions and public share links, and download atomic encrypted `.zip` backups (`VACUUM INTO` snapshot + encrypted blobs).
- **Authentication & security:**
  - Salted PBKDF2-SHA256 (`600,000` iterations) with constant-time verification.
  - Server-side revocable sessions stored in SQLite (`HttpOnly`, `SameSite=Lax`, `Secure` over HTTPS).
  - Fail-closed CSRF origin/scheme validation (`Sec-Fetch-Site`, `Origin`, `Referer`).
  - Per-IP login & token rate limiting with trusted reverse-proxy support (`STASH_TRUSTED_PROXY`).
  - Strict security headers (`CSP`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Cache-Control: no-store`) and explicit MIME allowlists on previews.
- **Automatic legacy migration:** On startup, any pre-HKDF items or blobs are automatically decrypted, re-encrypted in the current format, and old blob files are deleted.

## Quick Start

Copy/edit [run.ps1](run.ps1) (Windows) or [run.sh](run.sh) (Linux/macOS), replace the `<...>` placeholders (placeholder values are rejected at startup), and run `go run .`.

Generate a password hash safely via stdin (avoids shell history/process-list exposure):
```bash
echo "your-strong-password" | go run . -hash
```

### Environment Variables

| Variable | Required | Default | Purpose |
|---|---|---|---|
| `STASH_SECRET` | yes | — | Master secret (`>=16` chars, e.g. `openssl rand -hex 32`) for encryption and session signing. Losing it makes stored data unrecoverable. |
| `STASH_PASSWORD` | one of | — | Login password (placeholder `<...>` values are rejected). |
| `STASH_PASSWORD_HASH` | one of | — | Pre-computed hash from `stash -hash`; used instead of `STASH_PASSWORD`. |
| `STASH_USER` | no | `admin` | Login username. |
| `STASH_ADDR` | no | `127.0.0.1:8080` | Listen address (`0.0.0.0:8080` only on a trusted LAN). |
| `STASH_DATA` | no | `data` | Directory for `stash.db` (`0600`) and encrypted `blobs/`. |
| `STASH_MAX_UPLOAD_MB` | no | `100` | Maximum size (positive integer, MB) of an uploaded file or folder. |
| `STASH_API_TOKEN` | no | — | Optional Bearer token (`>=16` chars) enabling headless `curl` and `stash -push` uploads. |
| `STASH_TRUSTED_PROXY` | no | `127.0.0.1,::1` | Comma-separated trusted proxy IPs/CIDRs (or `none` to disable) for `X-Forwarded-For`, `Forwarded`, and `X-Forwarded-Proto`. |

### Headless CLI Push

Open **Vault → CLI API Keys** in the web UI to generate named `stsh_...` keys (hashed at rest with HMAC-SHA256 and revocable in one click; `STASH_API_TOKEN` in env is also supported):
```bash
export STASH_URL="https://stash.example.com"
export STASH_API_TOKEN="stsh_your_generated_key"

# Pipe command output
kubectl get pods -A | stash -push -title "Cluster pods" -tags "k8s,ops" -ttl 24h

# Upload a file (or use curl directly)
stash -push -tags "backup" -burn ./keys.tar.gz
```

## Layout
```
main.go        HTTP server, routes, handlers, security headers, CLI -hash & -push
auth.go        login, revocable sessions, Bearer API token, rate limiting, CSRF
store.go       SQLite, TTL/burn, tags/sort, zip browser, shares, encrypted backup
crypto.go      HKDF-SHA256, AES-256-GCM (AAD + 64 KiB seekable/ReadAt streams), PBKDF2
qr.go          pure-Go ISO/IEC 18004 SVG QR code encoder
thumb.go       pure-Go bilinear image thumbnailer
web/           embedded HTML templates, CSS, JS, SVG/PNG icons & PWA manifest
deploy/        systemd unit, Caddyfile (HTTPS + HSTS), and VPS install script
```

## Test
```bash
go test -v ./...
go vet ./...
```

## Docker
```bash
docker build -t stash .
docker run -d -p 127.0.0.1:8080:8080 -v stash-data:/data \
  -e STASH_SECRET="$(openssl rand -hex 32)" \
  -e STASH_PASSWORD="your-strong-password" \
  stash
```
Data (`stash.db` and encrypted `blobs/`) lives in the `/data` volume.

## Deploy to a Debian VPS (systemd + Caddy)

Deployment templates live in [deploy/](deploy/). On your local machine, build and upload to a private staging directory:
```bash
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
On first run, `install.sh` generates a random `STASH_SECRET` in `/etc/stash.env` and pauses before starting the service so you can set `STASH_PASSWORD_HASH` (using `/usr/local/bin/stash -hash`) or `STASH_PASSWORD`:
```bash
sudo nano /etc/stash.env
sudo systemctl enable --now stash
sudo systemctl reload caddy
```

To push subsequent updates from Windows PowerShell:
```powershell
.\deploy.ps1 -HostName your-vps-domain
```
Back up `/var/lib/stash` and keep a secure copy of `STASH_SECRET` (stored data cannot be decrypted without it).
