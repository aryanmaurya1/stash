# Stash

> **Warning: this is a vibe-coded app.** It was built with AI assistance and has not had a security audit or thorough testing. It may contain bugs or security issues, so use it at your own risk and don't rely on it as the only copy of important data.

Small self-hosted, encrypted stash for snippets, notes and files (including whole folders) that you can reach from any device. Built with Go, `html/template` and SQLite; no UI framework. Implements Phase 1 of [docs/stash.prd.txt](docs/stash.prd.txt); the build plan is in [docs/PLAN.md](docs/PLAN.md).

## Features
- Single-user login (salted PBKDF2 hash, signed HttpOnly session cookie, login rate limiting, CSRF origin checks).
- Newest-first feed of snippets, notes and files, with search and type filters.
- Copy for text items, download and delete (the delete also removes the stored blob).
- File picker with drag and drop; folders are uploaded as one `<folder>.zip`.
- Text and file contents are encrypted at rest with AES-256-GCM; stored file names are random, so path traversal isn't possible.

## Run
Start it with [run.ps1](run.ps1) (Windows) or [run.sh](run.sh) (Linux/macOS) after replacing the `<...>` placeholders, or set the variables yourself and run `go run .`.

| Variable | Required | Default | Purpose |
|---|---|---|---|
| `STASH_SECRET` | yes | - | Master key (>=16 chars) for encryption and session signing. Losing it makes stored data unrecoverable. |
| `STASH_PASSWORD` | one of | - | Login password. |
| `STASH_PASSWORD_HASH` | one of | - | Pre-computed hash from `go run . -hash <password>`; used instead of `STASH_PASSWORD`. |
| `STASH_USER` | no | `admin` | Login username. |
| `STASH_ADDR` | no | `127.0.0.1:8080` | Listen address (`0.0.0.0:8080` for all interfaces). |
| `STASH_DATA` | no | `data` | Directory for the SQLite DB and encrypted blobs (created on start). |
| `STASH_MAX_UPLOAD_MB` | no | `100` | Maximum size of an uploaded file or folder. |

Serve it over HTTPS (the cookie is `Secure` when the request is HTTPS or has `X-Forwarded-Proto: https`); on plain HTTP use only a trusted network.

## Layout
```
main.go        server, routes, handlers
auth.go        login, sessions, CSRF checks
store.go       SQLite + encrypted blob storage
crypto.go      AES-GCM and password hashing
web/           embedded templates/ and static/ assets
docs/          PRD and implementation plan
```

## Test
`go test ./...`

## Docker
```
docker build -t stash .
docker run -d -p 8080:8080 -v stash-data:/data \
  -e STASH_SECRET='<long-random-string>' -e STASH_PASSWORD='<your-password>' stash
```
Data (SQLite DB and encrypted blobs) lives in the `/data` volume.
