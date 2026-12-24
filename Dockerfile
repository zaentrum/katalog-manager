# Public-base build (GitHub Actions → ghcr.io). go.mod targets go 1.24.0;
# GOTOOLCHAIN=local avoids any toolchain download.
FROM golang:1.24-alpine AS build
ENV GOTOOLCHAIN=local
WORKDIR /src
RUN apk add --no-cache git
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/katalog-manager ./cmd/server

# ffmpeg: BtbN's static GPL build of the ffmpeg 7.1 release branch, pinned to a
# dated archive and checked against its sha256 — the same archive the
# transcoder's and chino-stream's images pin, so the catalog writes files with
# the release the pipeline reads them with (L.C16). The linuxarm64 archive is
# that release's too, for a build on an arm64 machine. The sha256 of each comes
# from the release's checksums.sha256. Override with --build-arg
# FFMPEG_BUILD_URL=... FFMPEG_SHA256=... (FFMPEG_ARM64_*) to pin a mirror.
FROM debian:12-slim AS media-tool
ARG FFMPEG_BUILD_URL=https://github.com/BtbN/FFmpeg-Builds/releases/download/autobuild-2026-07-31-14-10/ffmpeg-n7.1.5-12-g1fdbca85aa-linux64-gpl-7.1.tar.xz
ARG FFMPEG_SHA256=c1e6caf48923dd8e6bc5e54d51ba70c321175b8162ae9c414c392990e72f0e79
ARG FFMPEG_ARM64_BUILD_URL=https://github.com/BtbN/FFmpeg-Builds/releases/download/autobuild-2026-07-31-14-10/ffmpeg-n7.1.5-12-g1fdbca85aa-linuxarm64-gpl-7.1.tar.xz
ARG FFMPEG_ARM64_SHA256=a9a50c5782ef5e45306d58d1a9a819015b472d8da30ab6a77f15f571c861a71b
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl xz-utils \
    && rm -rf /var/lib/apt/lists/*
RUN set -e; \
    case "$(dpkg --print-architecture)" in \
      amd64) url="${FFMPEG_BUILD_URL}"; sum="${FFMPEG_SHA256}" ;; \
      arm64) url="${FFMPEG_ARM64_BUILD_URL}"; sum="${FFMPEG_ARM64_SHA256}" ;; \
      *) echo "no ffmpeg build is pinned for this architecture" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "$url" -o /tmp/ffmpeg.tar.xz; \
    echo "$sum  /tmp/ffmpeg.tar.xz" | sha256sum -c -; \
    mkdir -p /tmp/ffmpeg; \
    tar -xJf /tmp/ffmpeg.tar.xz -C /tmp/ffmpeg --strip-components=1; \
    install -m 0755 /tmp/ffmpeg/bin/ffmpeg /usr/local/bin/ffmpeg; \
    install -m 0755 /tmp/ffmpeg/bin/ffprobe /usr/local/bin/ffprobe; \
    rm -rf /tmp/ffmpeg /tmp/ffmpeg.tar.xz

# The build of ffmpeg links glibc and libgcc, which the static base has not.
# ffprobe stays behind: the tests read what was written with it, the service
# runs ffmpeg alone.
FROM gcr.io/distroless/cc-debian12:nonroot
COPY --from=media-tool /usr/local/bin/ffmpeg /usr/local/bin/ffmpeg
COPY --from=build /out/katalog-manager /katalog-manager
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/katalog-manager"]
LABEL org.opencontainers.image.source="https://github.com/zaentrum/katalog-manager"
LABEL org.opencontainers.image.title="katalog-manager"
LABEL org.opencontainers.image.description="Catalog-management API (Go + GraphQL) for the zaentrum platform"
