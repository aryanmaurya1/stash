# Stash

Small self-hosted, encrypted snippet/note/file stash. Go + `html/template`, SQLite, no UI framework. See [PLAN.md](PLAN.md) for the implementation plan; this implements Phase 1 of `stash.prd.txt`.

## Run
```powershell
$env:STASH_SECRET="long-random-string-at-least-16-chars"   # master encryption/session key; keep it safe
$env:STASH_USER="admin"
$env:STASH_PASSWORD="change-me"        # or STASH_PASSWORD_HASH (from: go run . -hash <password>)
go run .                               # http://127.0.0.1:8080
```
Optional: `STASH_ADDR`, `STASH_DATA` (default `data/`), `STASH_MAX_UPLOAD_MB` (default 100).
Losing `STASH_SECRET` makes stored data unrecoverable. Put it behind HTTPS (cookie is `Secure` when HTTPS / `X-Forwarded-Proto: https`).

## Test
`go test ./...`
