#!/usr/bin/env bash
# Run on the Debian VPS as a sudo-capable user, after copying the binary to
# ~/.cache/stash-deploy/stash (or passing a path as $2) and the deploy/ files
# next to this script:   ./install.sh <domain> [binary-path]
set -euo pipefail
DOMAIN="${1:?usage: $0 <domain> [binary-path]}"
BIN_SRC="${2:-$HOME/.cache/stash-deploy/stash}"
HERE="$(cd "$(dirname "$0")" && pwd)"

if [[ ! "$DOMAIN" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]]; then
  echo "error: invalid domain name: $DOMAIN" >&2
  exit 1
fi

if [ ! -f "$BIN_SRC" ] || [ -L "$BIN_SRC" ]; then
  echo "error: binary not found (or is a symlink): $BIN_SRC" >&2
  exit 1
fi

# 1. Caddy (official Debian repo)
if ! command -v caddy >/dev/null; then
  sudo apt-get update
  sudo apt-get install -y debian-keyring debian-archive-keyring apt-transport-https curl gpg
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | sudo gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' | sudo tee /etc/apt/sources.list.d/caddy-stable.list
  sudo apt-get update
  sudo apt-get install -y caddy
fi

# 2. User, binary, data dir
id stash >/dev/null 2>&1 || sudo useradd -r -s /usr/sbin/nologin stash
sudo install -m 755 "$BIN_SRC" /usr/local/bin/stash
rm -f "$BIN_SRC"
sudo install -d -o stash -g stash -m 700 /var/lib/stash

# 3. Config (generate a random STASH_SECRET on first install; do not start until password is set)
NEEDS_CONFIG=0
if [ ! -f /etc/stash.env ]; then
  SECRET="$(openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  sed "s|^STASH_SECRET=.*|STASH_SECRET=${SECRET}|" "$HERE/stash.env.example" | sudo tee /etc/stash.env >/dev/null
  sudo chown root:stash /etc/stash.env
  sudo chmod 640 /etc/stash.env
  NEEDS_CONFIG=1
fi

# 4. systemd + Caddy
sudo install -m 644 "$HERE/stash.service" /etc/systemd/system/stash.service
sed "s|stash.example.com|${DOMAIN}|g" "$HERE/Caddyfile" | sudo tee /etc/caddy/Caddyfile >/dev/null
sudo systemctl daemon-reload

# 5. Firewall (if ufw is present)
if command -v ufw >/dev/null; then sudo ufw allow 22/tcp; sudo ufw allow 80/tcp; sudo ufw allow 443/tcp; fi

if [ "$NEEDS_CONFIG" -eq 1 ] || sudo grep -qE '^STASH_(SECRET|PASSWORD)=<.*>$' /etc/stash.env; then
  echo ">>> /etc/stash.env has a generated STASH_SECRET, but STASH_PASSWORD is not configured yet."
  echo ">>> Set STASH_PASSWORD_HASH (via: /usr/local/bin/stash -hash) or STASH_PASSWORD in /etc/stash.env, then run:"
  echo ">>>   sudo systemctl enable --now stash && sudo systemctl reload caddy"
  exit 0
fi

sudo systemctl enable --now stash
sudo systemctl reload caddy || sudo systemctl restart caddy
echo "Done. Visit https://$DOMAIN  (logs: journalctl -u stash -f)"
