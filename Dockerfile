ARG BYPARR_IMAGE=ghcr.io/thephaseless/byparr:latest

FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm AS build
ARG TARGETOS=linux
ARG TARGETARCH
ARG SOURCE_REVISION=unknown
# APP_VERSION is what the binary reports as its version and what the built-in
# updater compares against the latest release tag. The release workflow passes
# the tag; a plain local build stays "dev" (treated as 0.0.0-dev by the updater).
ARG APP_VERSION=dev
ARG GIT_BRANCH=docker
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X jacorange/server.Version=$APP_VERSION -X jacorange/server.GitSha=$SOURCE_REVISION -X jacorange/server.GitBranch=$GIT_BRANCH" \
    -o /out/jacorange ./cmd

# gost — локальный SOCKS5-прокси. В образ копируется только статический бинарник
# из официального multi-arch образа.
FROM gogost/gost:latest AS gost

# Единый runtime-образ: jacorange + Byparr (Camoufox/Playwright) + gost.
# Базой служит официальный multi-arch образ Byparr, чтобы не дублировать
# библиотеки и браузерные зависимости; supervisor управляет тремя процессами
# внутри одного контейнера.
FROM ${BYPARR_IMAGE} AS runtime
ARG APP_VERSION=dev
ARG SOURCE_REVISION=unknown
LABEL org.opencontainers.image.title="JacOrange" \
      org.opencontainers.image.description="JacOrange with embedded Byparr and gost" \
      org.opencontainers.image.source="https://github.com/iAHTOH/JacOrange" \
      org.opencontainers.image.url="https://github.com/iAHTOH/JacOrange" \
      org.opencontainers.image.revision=$SOURCE_REVISION \
      org.opencontainers.image.version=$APP_VERSION

USER root
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends supervisor \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /data /etc/jacorange \
    && chown 1000:1000 /data

COPY --from=build --chmod=0755 /out/jacorange /usr/local/bin/jacorange
COPY --from=gost /bin/gost /usr/local/bin/gost
COPY docker/supervisord.conf /etc/jacorange/supervisord.conf
COPY --chmod=0755 \
    docker/wait-port.sh \
    docker/gost-start.sh \
    docker/byparr-start.sh \
    docker/jacorange-start.sh \
    /usr/local/bin/

# Byparr в контейнере слушает только loopback: наружу опубликован лишь 9117.
ENV TZ=Europe/Moscow
USER 1000:1000
WORKDIR /data
VOLUME ["/data"]
EXPOSE 9117
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
    CMD curl -fsS http://127.0.0.1:9117/health >/dev/null \
        && supervisorctl -c /etc/jacorange/supervisord.conf status >/dev/null || exit 1
ENTRYPOINT ["/usr/bin/tini", "-g", "--"]
CMD ["/usr/bin/supervisord", "-c", "/etc/jacorange/supervisord.conf"]
