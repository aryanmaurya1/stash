# Stash – Implementation Plan (Phase 1 / v1 MVP)

Stack: Go, `net/http`, `html/template`, SQLite (pure-Go `modernc.org/sqlite`), vanilla CSS/JS (tiny). Stdlib crypto only.

## Steps
1. **Repo setup** – `git init`, `.gitignore` (data dir, binaries), `go mod init stash`.
2. **Config** (`config.go`) – env vars: `STASH_USER`, `STASH_PASSWORD` (hashed in memory at start) or `STASH_PASSWORD_HASH`, `STASH_SECRET` (master key, hex/any string → SHA-256 → 32-byte AES key and HMAC key), `STASH_ADDR`, `STASH_DATA`, `STASH_MAX_UPLOAD`.
3. **Crypto** (`crypto.go`) – AES-256-GCM seal/open with random nonce; PBKDF2-SHA256 salted password hash (`crypto/pbkdf2`), constant-time compare.
4. **Storage** (`store.go`) – SQLite table `items(id, type, title, filename, size, body_enc, blob_name, created_at)`. Text bodies are encrypted. Search on text bodies requires decrypting → done in Go (single-user scale). Blobs are written as `<random-hex>.bin` encrypted files inside `data/blobs`; original filename is only metadata (sanitized with `filepath.Base` + stripping control chars), so path traversal is impossible. Delete removes row + blob.
5. **Auth** (`auth.go`) – login/logout, HMAC-signed session cookie (HttpOnly, SameSite=Lax, Secure when TLS or `X-Forwarded-Proto: https`), expiry, middleware that redirects unauthenticated requests to `/login`; CSRF protection for POSTs via SameSite + Origin/Sec-Fetch-Site check; basic login rate limiting.
6. **Handlers** (`handlers.go`) – `GET /` feed (with `?q=` & `?type=`), `POST /items` (snippet/note/file multipart), `GET /files/{id}` download (`Content-Disposition: attachment`, `nosniff`), `GET /items/{id}/raw` for copy, `POST /items/{id}/delete`, `POST /logout`.
7. **UI** (`templates/`, `static/`) – login page, one-column feed, composer (type tabs: Snippet/Note/File), search + type filter, badges, Copy button (clipboard API + "Copied" feedback), delete with `confirm()`, new items appear at top via JS fetch + feed refresh (no full reload). Responsive CSS, wrapping monospace, ≥44px tap targets, no horizontal overflow at 375px. Assets via `embed`.
8. **Tests** (`*_test.go`) – crypto round-trip, filename sanitization/traversal, auth redirect, create/search/filter/delete incl. blob removal, ciphertext-on-disk check.
9. **Verify & document** – `go vet`, `go test`, run server and smoke-test with curl, README with run instructions; commit.

## Out of scope (Phase 2 roadmap)
TTL, paste upload, thumbnails, PWA/pinning – design keeps schema extensible (`expires_at` can be added later).
