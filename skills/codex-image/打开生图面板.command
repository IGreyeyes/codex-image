#!/bin/sh
set -eu
image_dir=$(CDPATH= cd "$(dirname "$0")" && pwd)
case "$(uname -m)" in
  arm64) image_arch=arm64 ;;
  *) image_arch=amd64 ;;
esac
image_bin="$image_dir/bin/codex-image-darwin-$image_arch"
chmod +x "$image_bin"
exec "$image_bin" panel --out-dir "$HOME/Pictures/Codex Image"
