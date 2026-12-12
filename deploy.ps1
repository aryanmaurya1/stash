param(
    [string]$HostName = "admin@redmatter.fun"
)

$ErrorActionPreference = "Stop"

New-Item -ItemType Directory -Force -Path ".\dist" | Out-Null

Write-Host "Building linux/amd64 binary..." -ForegroundColor Cyan
$env:CGO_ENABLED = "0"
$env:GOOS = "linux"
$env:GOARCH = "amd64"
go build -trimpath -ldflags="-s -w" -o ".\dist\stash-linux-amd64" .
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "Uploading binary to $HostName..." -ForegroundColor Cyan
scp ".\dist\stash-linux-amd64" "${HostName}:/tmp/stash"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "Installing binary and restarting stash on $HostName..." -ForegroundColor Cyan
ssh -t $HostName "sudo install -m 755 /tmp/stash /usr/local/bin/stash && sudo systemctl restart stash && sudo systemctl status stash --no-pager"
