# Wiregress 构建脚本：重新生成 ico 和 syso，然后交叉编译两个 windows/amd64 exe。
#
#   make          生成图标资源并构建 dist/wiregress.exe 和 dist/wiregress-cli.exe
#   make ico      只重新生成 assets/icon/*.ico
#   make syso     只重新生成 cmd/*/rsrc_windows_amd64.syso
#   make linux    交叉编译 dist/wiregress-linux-amd64（linux/amd64 静态可执行文件）
#   make docker   构建 linux/amd64 Docker 镜像 $(IMAGE)
#   make test     go vet（本机 + windows + linux）和 go test
#   make release  在 dist/ 下生成 Windows zip、Linux tar.gz、docker-compose.yml 和 SHA256SUMS
#
# 版本号来自 VERSION 文件，commit 来自 git rev-parse --short HEAD（不在 git 仓库里时为空）。

GO         ?= go
WINRES     ?= github.com/tc-hib/go-winres@v0.3.3
WINENV      = GOOS=windows GOARCH=amd64 CGO_ENABLED=0
LINUXENV    = GOOS=linux GOARCH=amd64 CGO_ENABLED=0
IMAGE      ?= swr.cn-north-4.myhuaweicloud.com/infrawaves/wiregress:$(VERSION)
SHA256     ?= $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo "shasum -a 256")

VERSION    := $(shell tr -d ' \t\r\n' < VERSION)
COMMIT     := $(shell git rev-parse --short HEAD 2>/dev/null)
# Windows 资源里的版本是四段格式，例如 0.1.0 -> 0.1.0.0
BASE_VERSION := $(firstword $(subst -, ,$(VERSION)))
WINVER      = $(BASE_VERSION).0
WINRES_VER  = --file-version $(WINVER) --product-version $(WINVER)
VERSION_PKG = wiregress/internal/version
VERSION_LDFLAGS = -X $(VERSION_PKG).Version=$(VERSION) -X $(VERSION_PKG).Commit=$(COMMIT)
RELEASE_ZIP = wiregress-$(VERSION)-windows-amd64.zip
RELEASE_LINUX_TGZ = wiregress-$(VERSION)-linux-amd64.tar.gz

.PHONY: all build linux docker ico syso test release clean-dist

all: build

# 强制重新生成（输出内容是确定的，没有变化时文件内容不变）。
ico:
	$(GO) run ./tools/mkico -dir assets/icon

syso: ico
	$(GO) run $(WINRES) make --in cmd/wiregress/winres/winres.json --out cmd/wiregress/rsrc --arch amd64 $(WINRES_VER)
	$(GO) run $(WINRES) make --in cmd/wiregress-cli/winres/winres.json --out cmd/wiregress-cli/rsrc --arch amd64 $(WINRES_VER)

build: syso
	mkdir -p dist
	$(WINENV) $(GO) build -trimpath -ldflags "-H windowsgui -s -w $(VERSION_LDFLAGS)" -o dist/wiregress.exe ./cmd/wiregress
	$(WINENV) $(GO) build -trimpath -ldflags "-s -w $(VERSION_LDFLAGS)" -o dist/wiregress-cli.exe ./cmd/wiregress-cli

linux:
	mkdir -p dist
	$(LINUXENV) $(GO) build -trimpath -ldflags "-s -w $(VERSION_LDFLAGS)" -o dist/wiregress-linux-amd64 ./cmd/wiregress-cli

docker: linux
	docker build --platform linux/amd64 -f Dockerfile -t $(IMAGE) .

# 打包 Windows zip、Linux tar.gz 与 docker-compose.yml；SHA256SUMS 记录三者的校验和。
release: build linux
	sh scripts/third_party_licenses.sh dist/THIRD_PARTY_LICENSES.txt
	cd dist && zip -q -j -FS $(RELEASE_ZIP) wiregress.exe wiregress-cli.exe ../README.md ../README-CN.md ../LICENSE ../NOTICE THIRD_PARTY_LICENSES.txt
	tar -czf dist/$(RELEASE_LINUX_TGZ) -C $(CURDIR)/dist wiregress-linux-amd64 THIRD_PARTY_LICENSES.txt -C $(CURDIR) README.md README-CN.md LICENSE NOTICE docker-compose.yml
	cp docker-compose.yml dist/docker-compose.yml
	cd dist && $(SHA256) $(RELEASE_ZIP) $(RELEASE_LINUX_TGZ) docker-compose.yml > SHA256SUMS

test:
	$(GO) vet ./...
	$(WINENV) $(GO) vet ./...
	$(LINUXENV) $(GO) vet ./...
	$(GO) test -count=1 ./...
