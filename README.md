# Stash

<p align="left">
  <img src="web/static/icon.svg" alt="Stash Vault Icon" width="64" height="64">
</p>

Self-hosted, single-user encrypted vault for **snippets**, **Markdown notes**, **masked secrets**, and **files/folders** that you can reach from any device. Built with Go, `html/template`, and pure-Go SQLite — zero JS frameworks, zero external CDN assets, single static binary.

## Features
- **Encrypted at rest:** Text items and file blobs are encrypted with **AES-256-GCM** using HKDF-SHA256 derived keys and per-item/per-blob AAD. Files are stream-encrypted in 64 KiB chunks (`STSH1`), supporting HTTP `Range` seeking in constant memory.
- **Masked secrets:** Secret items are never embedded in the feed HTML DOM; plaintext is fetched on demand (`GET /items/{id}/body`) only when you click Reveal, Copy, or Edit.
- **Fast media & text previews:** Images render lightweight, encrypted-at-rest JPEG thumbnails (`GET /items/{id}/thumb`) in the feed while linking to the full-resolution original. Audio, video, and detected text files (`.txt`, `.md`, `.json`, `.log`, `.yaml`, `.env`, etc.) preview inline, with one-click copy for text files.
- **Files & folders:** Drag-and-drop multiple files or entire folders (automatically zipped using a private temp file and stream-encrypted). Stored blob names are random 128-bit hex strings.
- **Authentication & security:**
  - Salted PBKDF2-SHA256 (`600,000` iterations) with constant-time verification.
  - Server-side revocable sessions stored in SQLite (`HttpOnly`, `SameSite=Lax`, `Secure` over HTTPS).
  - Fail-closed CSRF origin/scheme validation (`Sec-Fetch-Site`, `Origin`, `Referer`).
  - Per-IP login rate limiting with trusted reverse-proxy support (`STASH_TRUSTED_PROXY`).
  - Strict security headers (`CSP`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Cache-Control: no-store`) and explicit MIME allowlists on previews.
- **Obsidian workspace UI:** Responsive two-column layout with sticky composer rail, live search (`/`), type filters, pinning, inline editing, pagination, toast feedback, keyboard shortcuts (`Ctrl+Enter` to save, `Esc` to cancel), and PWA/favicon icons.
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
| `STASH_TRUSTED_PROXY` | no | — | Comma-separated trusted proxy IPs/CIDRs (e.g. `127.0.0.1,::1`) for `X-Forwarded-For` and `X-Forwarded-Proto`. |

## Layout
```
main.go        HTTP server, routes, handlers, security headers, CLI -hash
auth.go        login, revocable sessions, trusted-proxy rate limiting, CSRF
store.go       SQLite, streaming blobs, encrypted thumbnails, legacy migration
crypto.go      HKDF-SHA256, AES-256-GCM (AAD + 64 KiB chunked streams), PBKDF2
thumb.go       pure-Go bilinear image thumbnailer
web/           embedded HTML templates, CSS, JS, SVG/PNG icons & manifest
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
