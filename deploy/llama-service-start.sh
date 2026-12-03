#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
. "$script_dir/llama-key.sh"

server=${LLAMA_SERVER_BIN:-"$HOME/.local/share/llama-embeddings/release.b8100/llama-server"}
model=${LLAMA_MODEL_PATH:-"$HOME/.local/share/llama-embeddings/granite-small-q8_0.gguf"}
key_file=${LLAMA_API_KEY_FILE:-"${XDG_CONFIG_HOME:-"$HOME/.config"}/llama-embeddings/api-key"}
port=${LLAMA_PORT:-8081}
threads=${LLAMA_THREADS:-8}

[ -x "$server" ] || { echo "llama-server is not executable: $server" >&2; exit 1; }
[ -s "$model" ] || { echo "embedding model is missing: $model" >&2; exit 1; }
validate_api_key "$key_file" || { echo 'Embedding API key must contain one nonblank ASCII token.' >&2; exit 1; }
model_hash=$(sha256sum "$model")
case "$model_hash" in
  'aa62c9c395b307dffc22a5ac3a5073a9c690fc05ce8320f91ebfced90f01ba88 '*|'35b85dfa294e49c956eac472d518cce43d09f74547b9ba015acbfdf32cf041aa '*) ;;
  *) echo 'Embedding model SHA-256 does not match the pinned model.' >&2; exit 1 ;;
esac
case "${LLAMA_BIND-loopback}" in
  loopback)
    host=127.0.0.1
    ;;
  docker-bridge)
    host=$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')
    case "$host" in
      ''|0.0.0.0|*[!0-9.]*) echo 'Docker bridge has no usable IPv4 gateway.' >&2; exit 1 ;;
    esac
    command -v ip >/dev/null 2>&1 || { echo 'iproute2 is required to verify the Docker bridge gateway.' >&2; exit 1; }
    route=$(ip -4 route get "$host" 2>/dev/null) || { echo 'Docker bridge gateway is not on the host.' >&2; exit 1; }
    case "$route" in
      "local $host "*) ;;
      *) echo 'Docker bridge gateway is not on the host.' >&2; exit 1 ;;
    esac
    ;;
  *) echo 'LLAMA_BIND must be loopback or docker-bridge.' >&2; exit 1 ;;
esac
case "$port" in
  ''|*[!0-9]*) echo 'LLAMA_PORT must be an integer from 1 through 65535.' >&2; exit 1 ;;
esac
[ "$port" -ge 1 ] && [ "$port" -le 65535 ] || { echo 'LLAMA_PORT must be an integer from 1 through 65535.' >&2; exit 1; }

config_dir=${XDG_CONFIG_HOME:-"$HOME/.config"}/llama-embeddings
umask 077
mkdir -p -- "$config_dir"
endpoint=$(mktemp "$config_dir/.endpoint.XXXXXXXX")
trap 'rm -f -- "$endpoint"' EXIT HUP INT TERM
printf 'http://%s:%s\n' "$host" "$port" > "$endpoint"
mv -f -- "$endpoint" "$config_dir/endpoint"
trap - EXIT HUP INT TERM

library_dir=$(CDPATH='' cd -- "$(dirname -- "$server")" && pwd)
exec env -i HOME="$HOME" PATH=/usr/bin:/bin LC_ALL=C LD_LIBRARY_PATH="$library_dir" "$server" \
  --model "$model" --alias granite-embedding-small-english-r2 --host "$host" --port "$port" --api-key-file "$key_file" \
  --embedding --pooling cls --parallel 2 --ctx-size 16384 --batch-size 8192 --ubatch-size 8192 \
  --flash-attn on --n-gpu-layers 0 --threads "$threads" --threads-batch "$threads" --threads-http 4 \
  --cache-ram 0 --no-cache-prompt --no-webui --offline --fit off
