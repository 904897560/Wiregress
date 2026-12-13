#!/bin/sh
# 汇总 Windows 构建实际用到的第三方模块许可证，输出到 $1（默认 dist/THIRD_PARTY_LICENSES.txt）。
set -e
out="${1:-dist/THIRD_PARTY_LICENSES.txt}"
mods=$(GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}}{{end}}{{end}}' ./cmd/wiregress ./cmd/wiregress-cli | sort -u)
: > "$out"
for m in $mods; do
  dir=$(go list -m -f '{{.Dir}}' "${m%@*}")
  lic=$(ls "$dir" | grep -iE '^(LICEN[CS]E|COPYING)' | head -1)
  printf '================================================================\n%s\n================================================================\n\n' "$m" >> "$out"
  if [ -n "$lic" ]; then cat "$dir/$lic" >> "$out"; else echo "(未找到许可证文件)" >> "$out"; fi
  printf '\n\n' >> "$out"
done
echo "$out: $(echo "$mods" | wc -l | tr -d ' ') 个模块"
