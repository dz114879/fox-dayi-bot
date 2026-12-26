#!/usr/bin/env bash
# Build from an offline source snapshot or a Git checkout, without reading .env.
set -euo pipefail
cd -- "$(dirname -- "$0")/.."
export LC_ALL=C
inputs=(cmd internal templates go.mod go.sum)
source_hash=$(find "${inputs[@]}" -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1)
ld="-s -w -X fox-dayi-bot/internal/ops.Source=$source_hash"
if [[ -d .git || -f .git ]] && git rev-parse --verify HEAD >/dev/null 2>&1; then
    rev=$(git rev-parse HEAD)
    if [[ -n $(git --no-optional-locks status --porcelain --untracked-files=all -- "${inputs[@]}") ]]; then
        rev+=-dirty
    fi
    ld+=" -X fox-dayi-bot/internal/ops.Commit=$rev"
fi
ld+=" -X fox-dayi-bot/internal/ops.Built=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -ldflags="$ld" \
    -o "${1:-./fox-dayi-bot}" ./cmd/fox-dayi-bot
