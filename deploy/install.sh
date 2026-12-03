#!/bin/sh
set -eu

repo=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
app_dir="$HOME/.local/share/turnpost"
state_dir="$HOME/.local/state/turnpost"
unit_dir="${XDG_CONFIG_HOME:-"$HOME/.config"}/systemd/user"

systemctl --user show-environment >/dev/null
legacy_app="$HOME/.local/share/amp/app"
if { [ -x "$legacy_app/amp" ] || [ -x "$legacy_app/node" ]; } && systemctl --user is-active --quiet amp.service; then
  echo 'Stop amp.service and migrate its board before deploying Turnpost. See docs/operations.md.' >&2
  exit 1
fi
install -d -m 700 -- "$app_dir" "$state_dir"
mkdir -p -- "$unit_dir"

release=$(mktemp -d "$app_dir/release.XXXXXXXX")
trap 'rm -rf -- "$release"' EXIT
(cd -- "$repo" && npm run build:viewer && go build -trimpath -o "$release/turnpost" ./cmd/turnpost)

previous=$(readlink -- "$app_dir/app" || true)
if [ -n "$previous" ]; then
  ln -s -- "$previous" "$release/previous"
  mv -Tf -- "$release/previous" "$app_dir/previous"
fi
if [ -f "$unit_dir/turnpost.service" ]; then
  cp -p -- "$unit_dir/turnpost.service" "$app_dir/turnpost.service.previous"
fi
ln -s -- "${release##*/}" "$release/next"
mv -Tf -- "$release/next" "$app_dir/app"
trap - EXIT

install -m 644 -- "$repo/deploy/turnpost.service" "$unit_dir/turnpost.service"
systemctl --user daemon-reload
systemctl --user enable turnpost.service
systemctl --user restart turnpost.service
