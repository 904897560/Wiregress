# syntax=docker/dockerfile:1
# 使用已交叉编译好的静态二进制 dist/wiregress-linux-amd64（通过 `make linux` 生成），
# 或在支持联网构建的环境使用 `make docker` 一键构建 linux/amd64 镜像。
FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
 && mkdir -p /data/config /data/files /etc/wiregress

COPY dist/wiregress-linux-amd64 /usr/local/bin/wiregress-cli

ENV XDG_CONFIG_HOME=/data/config \
    TZ=Asia/Shanghai

WORKDIR /data/files

ENTRYPOINT ["/usr/local/bin/wiregress-cli"]
CMD ["-config", "/data/config/config.json", "-import", "/etc/wiregress/wiregress.conf"]
