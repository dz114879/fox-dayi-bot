#!/usr/bin/env bash
# Offline acceptance. Build dependencies must already be in the Go module cache.
set -euo pipefail
umask 077
cd -- "$(dirname -- "$0")/.."
work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
unset DISCORD_BOT_TOKEN FOX_ALERT_WEBHOOK
cp config.example.toml "$work/config.toml"
mkdir "$work/runtime"
if [[ -x ./fox-dayi-bot ]]; then
    binary="$PWD/fox-dayi-bot"
else
    binary="$work/fox-dayi-bot"
fi
if [[ -f go.mod ]]; then
    export GOTOOLCHAIN=local GOPROXY=off GOTELEMETRY=off
    go mod verify
    go vet ./...
    go test -shuffle=on -count=1 -timeout=180s ./...
    binary="$work/fox-dayi-bot"
    bash tools/build.sh "$binary"
    "$binary" -version
fi
"$binary" -demo
"$binary" -config "$work/config.toml" -check
"$binary" -config "$work/config.toml" -check
if "$binary" -config "$work/missing.toml" -check >"$work/expected-error" 2>&1; then
    printf '%s\n' '缺少配置却通过校验'
    exit 1
fi
if command -v python3 >/dev/null; then
    FOX_TEST_BOT="$binary" python3 tools/test_migrate.py -v
    FOX_TEST_BOT="$binary" python3 tools/test_upgrade.py -v
else
    printf '%s\n' '跳过迁移和升级测试，需 Python 3.10 或更高版本及 SQLite 3.37 或更高版本'
fi
if command -v systemd-analyze >/dev/null; then
    # The actual installation lives under /opt. Verify an equivalent unit
    # pointing at this artifact without installing, reloading or starting it.
    escaped_file="$(printf '%s' "$binary" | sed 's/[&|\\]/\\&/g')"
    sed -e "s|/opt/fox-dayi-bot/fox-dayi-bot|\"$escaped_file\"|g" \
        -e "s|^WorkingDirectory=.*|WorkingDirectory=$work|" \
        deploy/fox-dayi-bot.service >"$work/fox-dayi-bot.service"
    XDG_RUNTIME_DIR="$work/runtime" systemd-analyze --user verify "$work/fox-dayi-bot.service"
    printf '%s\n' '已校验服务文件语法（临时路径，用户模式）'
else
    printf '%s\n' '跳过服务文件语法检查，需 systemd-analyze'
fi
printf '%s\n' '本机离线检查结束。实服和目标主机的检查项目见 CUTOVER.md。'
