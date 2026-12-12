# Stash launcher. Replace the placeholder values below.

# REQUIRED: master key for encryption + session signing (>=16 chars). Losing it makes data unrecoverable.
$env:STASH_SECRET = "<long-random-string-at-least-16-chars>"

# REQUIRED (one of): plaintext password, or a hash from: go run . -hash <password>
$env:STASH_PASSWORD = "<your-password>"
# $env:STASH_PASSWORD_HASH = "<pbkdf2$...>"   # if set, used instead of STASH_PASSWORD

# Optional (defaults shown)
$env:STASH_USER = "admin"
$env:STASH_ADDR = "0.0.0.0:8080"      # default 127.0.0.1:8080
$env:STASH_DATA = "data"              # DB + encrypted blobs directory
$env:STASH_MAX_UPLOAD_MB = "100"      # max file/folder upload size

go run .
