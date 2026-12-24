# syntax=docker/dockerfile:1
# check=skip=SecretsUsedInArgOrEnv
# (MM_AUTH_MODE names the sign-in method and is no secret.)
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

# Generated *_templ.go files and app.css are committed.
COPY . .

ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    export CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH; \
    pkg=github.com/daknoblo/MediaManager/internal/version; \
    go build -trimpath -ldflags="-s -w -X $pkg.Version=${VERSION} -X $pkg.Commit=${COMMIT} -X $pkg.Date=${DATE}" \
        -o /out/mediamanager ./cmd/mediamanager && \
    go build -trimpath -ldflags="-s -w" -o /out/container-init ./cmd/container-init && \
    sh scripts/collect-licenses.sh /out/licenses

# Alpine for ffprobe, which reads the technical details of media files. A package
# is patched by its distribution and visible to the vulnerability scan.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS runtime
RUN apk upgrade --no-cache && apk add --no-cache ffmpeg tzdata
LABEL org.opencontainers.image.title="MediaManager" \
      org.opencontainers.image.description="Finds gaps in your media library, compares versions of files and suggests what to watch next." \
      org.opencontainers.image.source="https://github.com/daknoblo/MediaManager" \
      org.opencontainers.image.licenses="MIT"
WORKDIR /app
COPY --from=builder /out/mediamanager /app/mediamanager
COPY --from=builder /out/container-init /container-init
COPY --from=builder /out/licenses /licenses
RUN awk -F: 'BEGIN { print "Alpine packages in this image. Sources: https://gitlab.alpinelinux.org/alpine/aports"; print "" } \
    { key = $1; sub(/^[^:]*:/, "") } key == "P" { p = $0 } key == "V" { v = $0 } key == "L" { print p, v, "-", $0 }' \
    /lib/apk/db/installed > /licenses/alpine-packages.txt && \
    apk add -q --no-cache --virtual .texts spdx-licenses-text && mkdir /licenses/texts && \
    for id in $(sed -n 's/.* - //p' /licenses/alpine-packages.txt | tr ' ()' '\n\n\n' | sort -u); do \
        text=$(apk info -qL spdx-licenses-text | grep "/$id\.txt$" || true); \
        [ -z "$text" ] || cp "/$text" /licenses/texts/; \
    done && \
    apk del -q .texts && test -s /licenses/texts/GPL-2.0-or-later.txt && test -s /licenses/texts/LGPL-2.1-or-later.txt

# 8081 is for programs in the same network. It is not exposed on purpose.
ENV MM_ADDR=:8080 \
    MM_API_ADDR=:8081 \
    MM_API_MAX_BYTES=4194304 \
    MM_DATA_DIR=/appdata \
    MM_MEDIA_DIR=/data \
    MM_AUTH_MODE=access \
    TZ=Europe/Berlin \
    TMPDIR=/appdata \
    SQLITE_TMPDIR=/appdata

EXPOSE 8080
VOLUME ["/appdata"]

# Root only prepares /appdata; container-init continues as MM_UID:MM_GID, the
# owner of /data or 65532:65532.
USER 0:0
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD ["/container-init", "-healthcheck"]
ENTRYPOINT ["/container-init"]
