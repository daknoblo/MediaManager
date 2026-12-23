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

# distroless/static: no shell, no package manager.
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
LABEL org.opencontainers.image.title="MediaManager" \
      org.opencontainers.image.description="Finds gaps in your media library and suggests what to watch next." \
      org.opencontainers.image.source="https://github.com/daknoblo/MediaManager" \
      org.opencontainers.image.licenses="MIT"
WORKDIR /app
COPY --from=builder /out/mediamanager /app/mediamanager
COPY --from=builder /out/container-init /container-init
COPY --from=builder /out/licenses /licenses

ENV MM_ADDR=:8080 \
    MM_DATA_DIR=/appdata \
    MM_AUTH_MODE=access \
    TZ=Europe/Berlin \
    TMPDIR=/appdata \
    SQLITE_TMPDIR=/appdata

EXPOSE 8080
VOLUME ["/appdata"]

# Root only prepares /appdata; container-init continues as 65532:65532.
USER 0:0
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD ["/container-init", "-healthcheck"]
ENTRYPOINT ["/container-init"]
