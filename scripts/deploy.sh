#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "Usage: $0 [-i <ssh-key>] <host|user@host> [user] [ssh-key]"
}

SSH_KEY=""
POSITIONAL=()

while [[ $# -gt 0 ]]; do
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    -i|-k|--key|--identity)
      if [[ $# -lt 2 || -z "$2" ]]; then
        usage >&2
        exit 1
      fi
      SSH_KEY="$2"
      shift 2
      ;;
    --key=*|--identity=*)
      SSH_KEY="${1#*=}"
      if [[ -z "$SSH_KEY" ]]; then
        usage >&2
        exit 1
      fi
      shift
      ;;
    --)
      shift
      while [[ $# -gt 0 ]]; do
        POSITIONAL+=("$1")
        shift
      done
      ;;
    -*)
      usage >&2
      exit 1
      ;;
    *)
      POSITIONAL+=("$1")
      shift
      ;;
  esac
done

if [[ ${#POSITIONAL[@]} -lt 1 || ${#POSITIONAL[@]} -gt 3 ]]; then
  usage >&2
  exit 1
fi

HOST_NAME="${POSITIONAL[0]}"
if [[ ${#POSITIONAL[@]} -ge 2 && -n "${POSITIONAL[1]}" ]]; then
  USER_NAME="${POSITIONAL[1]}"
else
  USER_NAME="admin"
fi

if [[ ${#POSITIONAL[@]} -eq 3 ]]; then
  if [[ -n "$SSH_KEY" ]]; then
    echo "Error: SSH key specified multiple times." >&2
    usage >&2
    exit 1
  fi
  SSH_KEY="${POSITIONAL[2]}"
fi

if [[ "$HOST_NAME" == -* || "$USER_NAME" == -* ]]; then
  usage >&2
  exit 1
fi

if [[ "$SSH_KEY" == "~/"* ]]; then
  SSH_KEY="${HOME}/${SSH_KEY#\~/}"
fi

SSH_OPTS=()
if [[ -n "$SSH_KEY" ]]; then
  if [[ ! -f "$SSH_KEY" ]]; then
    echo "Error: SSH key not found: $SSH_KEY" >&2
    exit 1
  fi
  SSH_KEY="$(cd "$(dirname "$SSH_KEY")" && pwd)/$(basename "$SSH_KEY")"
  SSH_OPTS=(-i "$SSH_KEY")
fi

if [[ "$HOST_NAME" == *"@"* ]]; then
  TARGET="$HOST_NAME"
else
  TARGET="${USER_NAME}@${HOST_NAME}"
fi

info() {
  if [[ -t 1 ]]; then
    printf '\033[36m%s\033[0m\n' "$*"
  else
    printf '%s\n' "$*"
  fi
}

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST_DIR="$REPO_ROOT/dist"
BIN_PATH="$DIST_DIR/stash-linux-amd64"
cd "$REPO_ROOT"

mkdir -p "$DIST_DIR"

info "Typechecking and building Svelte frontend..."
npm --prefix web run check
npm --prefix web run build

info "Building linux/amd64 binary..."
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$BIN_PATH" .

info "Preparing private staging directory on $TARGET..."
ssh ${SSH_OPTS[@]+"${SSH_OPTS[@]}"} "$TARGET" "mkdir -p ~/.cache/stash-deploy && chmod 700 ~/.cache/stash-deploy"

info "Uploading binary to $TARGET..."
scp ${SSH_OPTS[@]+"${SSH_OPTS[@]}"} "$BIN_PATH" "${TARGET}:~/.cache/stash-deploy/stash"

info "Installing binary and restarting stash on $TARGET..."
ssh -t ${SSH_OPTS[@]+"${SSH_OPTS[@]}"} "$TARGET" "sudo install -m 755 ~/.cache/stash-deploy/stash /usr/local/bin/stash && rm -f ~/.cache/stash-deploy/stash && sudo systemctl restart stash && sudo systemctl status stash --no-pager"
