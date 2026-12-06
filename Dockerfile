FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26.11-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags='-s -w' -o /out/server ./cmd/server \
 && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags='-s -w' -o /out/client ./cmd/client \
 && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags='-s -w' -o /out/labctl ./cmd/labctl

FROM alpine:3.22 AS runtime-base
RUN apk add --no-cache ca-certificates \
 && addgroup -S -g 10001 homelabdock \
 && adduser -S -D -H -u 10001 -G homelabdock -h /data/workspace -s /bin/sh homelabdock \
 && mkdir -p /data \
 && chown 10001:10001 /data
WORKDIR /app

FROM runtime-base AS runtime
USER 10001:10001

FROM runtime-base AS server-runtime
RUN apk add --no-cache age curl git jq openssh-client openssh-server ripgrep rsync sops zstd \
 && age --version \
 && sops --version
USER 10001:10001

FROM server-runtime AS server
COPY --from=build --chown=10001:10001 /out/server /usr/local/bin/homelabdock-server
COPY --from=build --chown=10001:10001 /out/labctl /usr/local/bin/labctl
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/homelabdock-server"]

FROM runtime AS client
USER root
RUN apk add --no-cache openssh-client
USER 10001:10001
COPY --from=build --chown=10001:10001 /out/client /usr/local/bin/homelabdock-client
COPY --from=build --chown=10001:10001 /out/labctl /usr/local/bin/labctl
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/homelabdock-client"]

FROM runtime AS labctl
COPY --from=build --chown=10001:10001 /out/labctl /usr/local/bin/labctl
ENTRYPOINT ["/usr/local/bin/labctl"]
