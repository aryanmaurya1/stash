# Stash launcher. Replace the placeholder values below.

# REQUIRED: master key for encryption + session signing. Losing it makes data unrecoverable.
# Generate it with: openssl rand -hex 32
$env:STASH_SECRET = "<output-of-openssl-rand-hex-32>"

# REQUIRED (one of): plaintext password, or a PBKDF2 password hash
$env:STASH_PASSWORD = "<your-password>"
# $env:STASH_PASSWORD_HASH = "<pbkdf2$...>"   # if set, used instead of STASH_PASSWORD

# Optional (defaults shown)
$env:STASH_USER = "admin"
$env:STASH_ADDR = "127.0.0.1:8080"    # use 0.0.0.0:8080 only on a trusted LAN
$env:STASH_DATA = "data"              # DB + encrypted blobs directory
$env:STASH_MAX_UPLOAD_MB = "100"      # max file/folder upload size

$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
Push-Location $RepoRoot
try {
    go run .
} finally {
    Pop-Location
}
