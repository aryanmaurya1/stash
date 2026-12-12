#!/usr/bin/env bash
# Stash launcher. Replace the placeholder values below.
set -euo pipefail

# REQUIRED: master key for encryption + session signing (>=16 chars). Losing it makes data unrecoverable.
export STASH_SECRET="<long-random-string-at-least-16-chars>"

# REQUIRED (one of): plaintext password, or a hash from: go run . -hash <password>
export STASH_PASSWORD="<your-password>"
# export STASH_PASSWORD_HASH='<pbkdf2$...>'   # if set, used instead of STASH_PASSWORD

# Optional (defaults shown)
export STASH_USER="admin"
export STASH_ADDR="127.0.0.1:8080"    # use 0.0.0.0:8080 only on a trusted LAN
export STASH_DATA="data"              # DB + encrypted blobs directory
export STASH_MAX_UPLOAD_MB="100"      # max file/folder upload size

exec go run .
