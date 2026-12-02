#!/bin/sh
set -eu

case "$(uname -s):$(uname -m)" in
  Linux:x86_64) ;;
  *) echo 'The bundled llama.cpp release supports Linux x86-64.' >&2; exit 1 ;;
esac

repo=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
. "$repo/deploy/llama-key.sh"
data="$HOME/.local/share/llama-embeddings"
config="${XDG_CONFIG_HOME:-"$HOME/.config"}/llama-embeddings"
unit_dir="${XDG_CONFIG_HOME:-"$HOME/.config"}/systemd/user"
release="$data/release.b8100"
archive="$data/llama-b8100.tar.gz"
model="$data/granite-small-q8_0.gguf"
key="$config/api-key"

systemctl --user show-environment >/dev/null
umask 077
install -d -m 700 -- "$data" "$config"
mkdir -p -- "$unit_dir"
work=$(mktemp -d "$data/.install.XXXXXXXX")
temporary_key=
cleanup() {
  [ -z "$temporary_key" ] || rm -f -- "$temporary_key"
  rm -rf -- "$work"
}
trap cleanup EXIT HUP INT TERM

if [ -n "${LLAMA_ARCHIVE_FILE:-}" ]; then
  cp -- "$LLAMA_ARCHIVE_FILE" "$work/llama.tar.gz"
elif [ -e "$archive" ]; then
  cp -- "$archive" "$work/llama.tar.gz"
else
  curl --fail --location --silent --show-error --retry 3 \
    https://github.com/ggml-org/llama.cpp/releases/download/b8100/llama-b8100-bin-ubuntu-x64.tar.gz \
    -o "$work/llama.tar.gz"
fi
printf '%s  %s\n' b3904681289ef2e380f9bbe9649a1ade7944b79ac6b05376bdd4505caaa410cd "$work/llama.tar.gz" | sha256sum -c --status || {
  echo 'llama.cpp release SHA-256 mismatch.' >&2; exit 1;
}
if [ ! -e "$archive" ]; then
  cp -- "$work/llama.tar.gz" "$work/cache.tar.gz"
  mv -n -- "$work/cache.tar.gz" "$archive"
fi
printf '%s  %s\n' b3904681289ef2e380f9bbe9649a1ade7944b79ac6b05376bdd4505caaa410cd "$archive" | sha256sum -c --status || {
  echo 'Cached llama.cpp release SHA-256 mismatch.' >&2; exit 1;
}
tar -xzf "$work/llama.tar.gz" -C "$work"
[ -x "$work/llama-b8100/llama-server" ] || { echo 'llama-server is missing from the release.' >&2; exit 1; }
if [ -e "$release" ]; then
  [ -x "$release/llama-server" ] || { echo "Invalid existing release: $release" >&2; exit 1; }
  diff -qr --no-dereference "$work/llama-b8100" "$release" >/dev/null || {
    echo 'Existing llama.cpp release differs from the verified archive.' >&2; exit 1;
  }
else
  mv -- "$work/llama-b8100" "$release"
fi

if [ ! -e "$model" ]; then
  if [ -n "${LLAMA_MODEL_SOURCE:-}" ]; then
    cp -- "$LLAMA_MODEL_SOURCE" "$work/model.gguf"
  else
    curl --fail --location --silent --show-error --retry 3 \
      https://huggingface.co/mrutkows/granite-embedding-small-english-r2-GGUF/resolve/cc90d70b82f1494ff51ea48639cbf94b4081d8a8/granite-embedding-small-english-r2-Q8_0.gguf \
      -o "$work/model.gguf"
  fi
  model_hash=$(sha256sum "$work/model.gguf")
  case "$model_hash" in
    'aa62c9c395b307dffc22a5ac3a5073a9c690fc05ce8320f91ebfced90f01ba88 '*|'35b85dfa294e49c956eac472d518cce43d09f74547b9ba015acbfdf32cf041aa '*) ;;
    *) echo 'Embedding model SHA-256 mismatch.' >&2; exit 1 ;;
  esac
  mv -- "$work/model.gguf" "$model"
else
  model_hash=$(sha256sum "$model")
  case "$model_hash" in
    'aa62c9c395b307dffc22a5ac3a5073a9c690fc05ce8320f91ebfced90f01ba88 '*|'35b85dfa294e49c956eac472d518cce43d09f74547b9ba015acbfdf32cf041aa '*) ;;
    *) echo 'Existing embedding model SHA-256 mismatch.' >&2; exit 1 ;;
  esac
fi

if [ ! -e "$key" ]; then
  temporary_key=$(mktemp "$config/.api-key.XXXXXXXX")
  openssl rand -hex 32 > "$temporary_key"
  chmod 600 "$temporary_key"
  mv -n -- "$temporary_key" "$key"
  rm -f -- "$temporary_key"
  temporary_key=
fi
validate_api_key "$key" || { echo 'Embedding API key must contain one nonblank ASCII token.' >&2; exit 1; }
permissions=$(stat -c %a "$key")
[ "$((0$permissions & 077))" -eq 0 ] || { echo 'Embedding API key must not be accessible by group or others.' >&2; exit 1; }
[ "$(stat -c %u "$key")" = "$(id -u)" ] || { echo 'Embedding API key must be owned by the current user.' >&2; exit 1; }

install -m 755 -- "$repo/deploy/llama-service-start.sh" "$work/start"
install -m 644 -- "$repo/deploy/llama-key.sh" "$work/llama-key.sh"
mv -f -- "$work/llama-key.sh" "$data/llama-key.sh"
mv -f -- "$work/start" "$data/start"
install -m 644 -- "$repo/deploy/llama-embeddings.service" "$unit_dir/llama-embeddings.service"
systemctl --user daemon-reload
systemctl --user enable llama-embeddings.service
systemctl --user restart llama-embeddings.service
printf 'Installed llama-embeddings.service. API key: %s\n' "$key"
