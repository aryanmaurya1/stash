# Stash – Implementation Plan

Everything planned for v1 and the v2 roadmap is built. This page keeps the steps of the original plan and describes how each one works today; the first version is in the git history. Setup and operation are covered in the [README](../README.md), the requirements in [stash.prd.txt](stash.prd.txt).

Stack: Go with `net/http`, SQLite (pure-Go `modernc.org/sqlite`), `goldmark` for Markdown, and a Svelte 5 + Vite + TypeScript frontend embedded in the binary. Cryptography uses the Go standard library only.

## Steps
1. **Repo setup** – Go code in `internal/`, frontend in `web/`, run and deploy scripts in `scripts/`, server templates in `deploy/`.
2. **Config** (`internal/config`) – environment variables only, listed in the README. `STASH_SECRET` must be at least 32 characters for a new vault; HKDF-SHA256 derives separate encryption and signing keys from it.
3. **Crypto** (`internal/crypto`) – AES-256-GCM with a random nonce, bound to the item, file, or field it belongs to. Files use a chunked format (`STSH1`, 64 KiB chunks) that allows seeking and detects truncation. Passwords use PBKDF2-SHA256 with 600,000 iterations and a constant-time comparison.
4. **Storage** (`internal/store`)
   - SQLite tables: `items`, `item_files` (files of a bundle), `sessions`, `shares`, and `meta`.
   - Text, titles, filenames, tags, and session labels are encrypted. Item types, sizes, and timestamps are not. Search decrypts titles, filenames, and tags in Go, not the text, which is fine at single-user scale.
   - Files are encrypted as they arrive into `incoming/`, then moved to `blobs/<random-hex>.bin`. The original name is only metadata, so path traversal is impossible.
   - Filenames are cleaned of unsafe characters but keep a leading dot and their extension. Clashing names inside a folder or bundle archive get a number.
   - Items deleted while a backup is being written stay on disk until it is finished, so the backup is complete.
   - One process at a time holds a lock on the data directory. The server checks the secret before it changes any data.
   - `stash rotate-secret` re-encrypts the vault under a new secret. Vaults from older versions are upgraded on startup.
5. **Auth** (`internal/auth`) – random session tokens in an `HttpOnly`, `SameSite=Lax` cookie (`Secure` over HTTPS), stored as keyed hashes so they can be revoked, valid for 7 days. Cross-site requests are rejected by `Sec-Fetch-Site`, `Origin`, or `Referer`. Failed logins and unknown share tokens are rate limited per client.
6. **Handlers** (`internal/server`) – JSON API under `/api/`, public share pages under `/s/{token}`, and the PWA share target. The item and vault routes from earlier versions, without the `/api` prefix, still work. API requests without a session get `401`; the older `GET` routes redirect to the login page. Other errors: `400` for a malformed or cut-off request or an expiry (`ttl`) that is not understood, `408` for a stalled upload, `413` over the upload limit, and `422` for an item too damaged to decrypt. A download that fails partway is cut off, so the client does not keep an incomplete file.
7. **UI** (`web/src`) – login, composer (snippet, note, secret, files), card and table views, search with type and tag filters, and dialogs for editing, sharing, QR codes, and vault status. Dark and light mode, usable at 375 px.
8. **Tests** (`*_test.go`, `web/tests`) – encryption and truncation, plaintext-on-disk checks, uploads, sessions, rate limits, shares, burn-after-read, upgrades, backups, damaged data, and secret rotation. `svelte-check` covers the frontend types, and browser tests cover the composer, editing, copying, search, and sharing.
9. **Deployment** – static binary with a systemd unit and Caddy, or the Docker image.

## v2 roadmap
| Item | Where it ended up |
|---|---|
| Expiry (TTL) and cleanup | 15 minutes to 7 days in the UI, plus burn after reading |
| Paste upload | Text, images, and files; also drag and drop of files and folders |
| Thumbnails and preview | Encrypted JPEG thumbnails, turned upright for phone photos; previews for images, audio, video, PDF, text, and `.zip` contents |
| PWA, pinning, relabeling | Installable app with a share target, pinning, and full editing |

Added beyond the plan: masked secrets, bundles, tags, share links, QR codes, session management, and encrypted backups.
