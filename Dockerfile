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

# Runtime image.
#
# JacOrange no longer embeds a browser: Cloudflare challenges are solved by an
# external Byparr / FlareSolverr container reached over HTTP (see the
# `flaresolverr:` block in init.yaml). Everything that used to be installed
# here for that -- xvfb, xauth, fonts, GTK/X11 libraries, ffmpeg -- is gone, and
# so is the xvfb-run wrapper in CMD. What is left is a static binary plus CA
# roots, the timezone database and tini as PID 1.
#
# ffprobe is deliberately not installed: the `tracks` subsystem shells out to
# it, and `tracks` is off by default. If you enable tracks, add ffmpeg back
# here (or mount a static ffprobe into /usr/local/bin).
#
# Base images: official Docker Library images pinned by version
# (golang:1.26.12-bookworm / debian:bookworm-slim). The runtime image runs as an
# unprivileged user, installs only ca-certificates, tini, tzdata and wget for
# the healthcheck, and drops apt lists in the same layer.
FROM debian:bookworm-slim
ARG SOURCE_REVISION=unknown
LABEL org.opencontainers.image.revision=$SOURCE_REVISION
ENV TZ=Europe/Moscow HOME=/data
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    ca-certificates tini tzdata wget \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd -g 1000 jacorange \
    && useradd -u 1000 -g jacorange -d /data -s /usr/sbin/nologin jacorange \
    && mkdir -p /data && chown jacorange:jacorange /data
COPY --from=build /out/jacorange /usr/local/bin/jacorange
USER jacorange
WORKDIR /data
VOLUME ["/data"]
EXPOSE 9117
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:9117/health || exit 1
ENTRYPOINT ["/usr/bin/tini", "-g", "--"]
CMD ["/usr/local/bin/jacorange"]
