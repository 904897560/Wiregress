#!/bin/sh
# 根据版本号从 CHANGELOG.md 提取发布说明，并附上 Docker 镜像信息（可选）与 SHA256SUMS。
# 用法：sh scripts/release_notes.sh <version> [swr_image] [include_latest:true|false]
set -e

ver="$1"
swr_image="${2:-}"
include_latest="${3:-false}"

if [ -z "$ver" ]; then
  echo "usage: $0 <version> [swr_image] [include_latest]" >&2
  exit 1
fi

notes=$(awk -v v="$ver" '
  index($0, "## [" v "]") == 1 { f = 1; next }
  /^## \[/ { if (f) exit }
  f { print }
' CHANGELOG.md)

if [ -n "$(printf '%s' "$notes" | tr -d ' \t\r\n')" ]; then
  printf '%s\n' "$notes"
else
  printf 'Wiregress %s\n' "$ver"
fi

if [ -n "$swr_image" ]; then
  printf '\n### Docker 镜像（Linux x86_64）\n\n```sh\n'
  printf 'docker pull %s:%s\n' "$swr_image" "$ver"
  if [ "$include_latest" = "true" ]; then
    printf 'docker pull %s:latest\n' "$swr_image"
  fi
  printf '```\n'
fi

if [ -f dist/SHA256SUMS ]; then
  printf '\n---\n下载 `wiregress-%s-windows-amd64.zip`（Windows）、`wiregress-%s-linux-amd64.tar.gz`（Linux x86_64）或 `docker-compose.yml`（Docker Compose 部署）。SHA256：\n```\n' "$ver" "$ver"
  cat dist/SHA256SUMS
  printf '```\n'
fi
