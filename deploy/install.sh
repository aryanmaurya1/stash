#!/usr/bin/env bash
# Run on the Debian VPS as a sudo-capable user, after copying the binary to /tmp/stash
# and the deploy/ files next to this script:   ./install.sh <domain>
set -euo pipefail
DOMAIN="${1:?usage: $0 <domain>}"
HERE="$(cd "$(dirname "$0")" && pwd)"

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
sudo install -m 755 /tmp/stash /usr/local/bin/stash
sudo install -d -o stash -g stash -m 700 /var/lib/stash

# 3. Config (only created if missing; edit it afterwards!)
if [ ! -f /etc/stash.env ]; then
  sudo install -m 640 -o root -g stash "$HERE/stash.env.example" /etc/stash.env
  echo ">>> Edit /etc/stash.env and set STASH_SECRET and STASH_PASSWORD, then re-run or restart."
fi

# 4. systemd + Caddy
sudo install -m 644 "$HERE/stash.service" /etc/systemd/system/stash.service
sed "s/stash.example.com/$DOMAIN/" "$HERE/Caddyfile" | sudo tee /etc/caddy/Caddyfile >/dev/null
sudo systemctl daemon-reload
sudo systemctl enable --now stash
sudo systemctl reload caddy || sudo systemctl restart caddy

# 5. Firewall (if ufw is present)
if command -v ufw >/dev/null; then sudo ufw allow 22/tcp; sudo ufw allow 80/tcp; sudo ufw allow 443/tcp; fi
echo "Done. Visit https://$DOMAIN  (logs: journalctl -u stash -f)"
