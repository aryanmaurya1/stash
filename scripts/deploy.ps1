param(
    [Parameter(Mandatory = $true)]
    [string]$HostName,
    [string]$User = "admin"
)

$ErrorActionPreference = "Stop"
$Target = if ($HostName -match "@") { $HostName } else { "${User}@${HostName}" }
$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$DistDir = Join-Path $RepoRoot "dist"
$BinPath = Join-Path $DistDir "stash-linux-amd64"

New-Item -ItemType Directory -Force -Path $DistDir | Out-Null

Write-Host "Typechecking and building Svelte frontend..." -ForegroundColor Cyan
Push-Location $RepoRoot
try {
    npm --prefix web run check
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    npm --prefix web run build
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}

Write-Host "Building linux/amd64 binary..." -ForegroundColor Cyan
$env:CGO_ENABLED = "0"
$env:GOOS = "linux"
$env:GOARCH = "amd64"
Push-Location $RepoRoot
try {
    go build -trimpath -ldflags="-s -w" -o $BinPath .
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}

Write-Host "Preparing private staging directory on $Target..." -ForegroundColor Cyan
ssh $Target "mkdir -p ~/.cache/stash-deploy && chmod 700 ~/.cache/stash-deploy"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "Uploading binary to $Target..." -ForegroundColor Cyan
scp $BinPath "${Target}:~/.cache/stash-deploy/stash"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "Installing binary and restarting stash on $Target..." -ForegroundColor Cyan
ssh -t $Target "sudo install -m 755 ~/.cache/stash-deploy/stash /usr/local/bin/stash && rm -f ~/.cache/stash-deploy/stash && sudo systemctl restart stash && sudo systemctl status stash --no-pager"
