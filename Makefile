# Wiregress 构建脚本：重新生成 ico 和 syso，然后交叉编译两个 windows/amd64 exe。
#
#   make          生成图标资源并构建 dist/wiregress.exe 和 dist/wiregress-cli.exe
#   make ico      只重新生成 assets/icon/*.ico
#   make syso     只重新生成 cmd/*/rsrc_windows_amd64.syso
#   make test     go vet（本机 + windows）和 go test

GO         ?= go
WINRES     ?= github.com/tc-hib/go-winres@v0.3.3
WINENV      = GOOS=windows GOARCH=amd64 CGO_ENABLED=0

.PHONY: all build ico syso test clean-dist

all: build

# 强制重新生成（输出内容是确定的，没有变化时文件内容不变）。
ico:
	$(GO) run ./tools/mkico -dir assets/icon

syso: ico
	$(GO) run $(WINRES) make --in cmd/wiregress/winres/winres.json --out cmd/wiregress/rsrc --arch amd64
	$(GO) run $(WINRES) make --in cmd/wiregress-cli/winres/winres.json --out cmd/wiregress-cli/rsrc --arch amd64

build: syso
	mkdir -p dist
	$(WINENV) $(GO) build -trimpath -ldflags "-H windowsgui -s -w" -o dist/wiregress.exe ./cmd/wiregress
	$(WINENV) $(GO) build -trimpath -ldflags "-s -w" -o dist/wiregress-cli.exe ./cmd/wiregress-cli

test:
	$(GO) vet ./...
	$(WINENV) $(GO) vet ./...
	$(GO) test -count=1 ./...
