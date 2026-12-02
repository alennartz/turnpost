#!/bin/sh
set -eu

repo=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
app_dir="$HOME/.local/share/amp"
state_dir="$HOME/.local/state/amp"
unit_dir="${XDG_CONFIG_HOME:-"$HOME/.config"}/systemd/user"

systemctl --user show-environment >/dev/null
if [ -x "$app_dir/app/node" ] && systemctl --user is-active --quiet amp.service; then
  echo 'Stop amp.service, back up the board, and run backfill before deploying Go.' >&2
  exit 1
fi
install -d -m 700 -- "$app_dir" "$state_dir"
mkdir -p -- "$unit_dir"

release=$(mktemp -d "$app_dir/release.XXXXXXXX")
trap 'rm -rf -- "$release"' EXIT
(cd -- "$repo" && npm run build:viewer && go build -trimpath -o "$release/amp" ./cmd/amp)

previous=$(readlink -- "$app_dir/app" || true)
if [ -n "$previous" ]; then
  ln -s -- "$previous" "$release/previous"
  mv -Tf -- "$release/previous" "$app_dir/previous"
fi
if [ -f "$unit_dir/amp.service" ]; then
  cp -p -- "$unit_dir/amp.service" "$app_dir/amp.service.previous"
fi
ln -s -- "${release##*/}" "$release/next"
mv -Tf -- "$release/next" "$app_dir/app"
trap - EXIT

install -m 644 -- "$repo/deploy/amp.service" "$unit_dir/amp.service"
systemctl --user daemon-reload
systemctl --user enable amp.service
systemctl --user restart amp.service
