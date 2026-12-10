FROM golang:1.25-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY VERSION CHANGELOG.md version.go ./
COPY cmd ./cmd
COPY internal ./internal
COPY web ./web
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/claude2api ./cmd/server

FROM alpine:3.24
WORKDIR /app
# mihomo：内置机场托管（订阅解析 + 每节点本地 socks 端口），版本固定便于复现。
ARG MIHOMO_VERSION=v1.19.2
RUN apk add --no-cache ca-certificates curl \
    && curl -fsSL -o /tmp/mihomo.gz "https://github.com/MetaCubeX/mihomo/releases/download/${MIHOMO_VERSION}/mihomo-linux-amd64-${MIHOMO_VERSION}.gz" \
    && gunzip /tmp/mihomo.gz && mv /tmp/mihomo /usr/local/bin/mihomo && chmod +x /usr/local/bin/mihomo \
    && apk del curl
COPY --from=builder /out/claude2api .
COPY config.example.yaml config.yaml
EXPOSE 8787
CMD ["./claude2api"]
