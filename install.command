#!/bin/sh
set -eu
root=$(CDPATH= cd "$(dirname "$0")" && pwd)
src="$root/skills/codex-image"
dest="${CODEX_HOME:-$HOME/.codex}/skills/codex-image"
case "$(uname -m)" in
  arm64) arch=arm64 ;;
  *) arch=amd64 ;;
esac
if [ ! -f "$src/SKILL.md" ] || [ ! -f "$src/bin/codex-image-darwin-$arch" ]; then
  echo "请完整解压 ZIP 后再运行 install.command。" >&2
  exit 1
fi
if [ -e "$dest" ] || [ -L "$dest" ] || [ -f "$HOME/.agents/skills/codex-image/SKILL.md" ]; then
  echo "已有同名技能或目录，本次没有覆盖。升级方法见 README.md。" >&2
  exit 1
fi
mkdir -p "$(dirname "$dest")"
cp -R "$src" "$dest"
chmod +x "$dest"/bin/codex-image-darwin-* "$dest"/*.command
printf 'Codex Image 已安装到 %s\n' "$dest"
if [ "${1:-}" != "--quiet" ]; then "$dest/bin/codex-image-darwin-$arch" configure; fi
echo '可在配置页选择 Codex 调用偏好，或在新对话输入 $codex-image。'
echo '账号模式无需密钥。选择 API 服务时只在本机配置页输入密钥。'
