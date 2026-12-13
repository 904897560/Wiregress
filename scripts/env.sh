# 用法：source scripts/env.sh
# 使用项目内 .toolchain/ 下的便携版 Go，不依赖系统 Go。
_root="$(cd "$(dirname "${BASH_SOURCE[0]:-${(%):-%x}}")/.." && pwd)"
export PATH="$_root/.toolchain/go/bin:$PATH"
export GOPATH="$_root/.toolchain/gocache/gopath"
export GOCACHE="$_root/.toolchain/gocache/build"
export GOMODCACHE="$_root/.toolchain/gocache/mod"
export GOTOOLCHAIN=local
unset _root
