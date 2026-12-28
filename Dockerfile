# syntax=docker/dockerfile:1

FROM golang:1.27-trixie AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH:-amd64} go build -trimpath -ldflags="-s -w" -o /out/mongodb-gachi-backup ./cmd/mongodb-gachi-backup

FROM debian:trixie-slim AS tools

ARG MONGO_TOOLS_VERSION=100.20.1
ARG TARGETARCH

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
      curl \
      tar \
      zstd \
    && rm -rf /var/lib/apt/lists/* \
    && case "${TARGETARCH:-amd64}" in \
         amd64) MONGO_ARCH="x86_64" ;; \
         arm64) MONGO_ARCH="arm64" ;; \
         *) echo "Unsupported arch: ${TARGETARCH}" >&2; exit 1 ;; \
       esac \
    && curl -fsSL "https://fastdl.mongodb.org/tools/db/mongodb-database-tools-debian13-${MONGO_ARCH}-${MONGO_TOOLS_VERSION}.tgz" -o /tmp/mongo-tools.tgz \
    && tar -xzf /tmp/mongo-tools.tgz -C /tmp \
    && install -m 0755 /tmp/mongodb-database-tools-*/bin/mongodump /usr/local/bin/mongodump \
    && install -m 0755 /tmp/mongodb-database-tools-*/bin/mongorestore /usr/local/bin/mongorestore \
    && rm -rf /tmp/mongo-tools.tgz /tmp/mongodb-database-tools-* \
    && mongodump --version \
    && mongorestore --version \
    && zstd --version \
    && tar --version | head -n 1

# Collect external binaries and their non-base shared library dependencies into /rootfs.
# Base glibc/dynamic-loader libraries are already provided by distroless/base-debian13.
RUN set -eu \
    && mkdir -p /rootfs/usr/local/bin /rootfs/usr/bin /rootfs-dirs/state /rootfs-dirs/work \
    && cp -a /usr/local/bin/mongodump /rootfs/usr/local/bin/mongodump \
    && cp -a /usr/local/bin/mongorestore /rootfs/usr/local/bin/mongorestore \
    && cp -a /usr/bin/zstd /rootfs/usr/bin/zstd \
    && cp -a /usr/bin/tar /rootfs/usr/bin/tar \
    && for bin in /usr/local/bin/mongodump /usr/local/bin/mongorestore /usr/bin/zstd /usr/bin/tar; do \
         ldd "$bin" | awk '/=> \// { print $3 } /^\t\// { print $1 }' | while read -r lib; do \
           case "$(basename "$lib")" in \
             libc.so.*|libm.so.*|libpthread.so.*|libdl.so.*|librt.so.*|libresolv.so.*|libnss_*.so.*|ld-linux*.so.*) \
               continue ;; \
           esac; \
           real="$(readlink -f "$lib")"; \
           dest_dir="/rootfs$(dirname "$real")"; \
           mkdir -p "$dest_dir"; \
           dest_file="$dest_dir/$(basename "$lib")"; \
           [ -e "$dest_file" ] || cp "$real" "$dest_file"; \
         done; \
       done \
    && find /rootfs -maxdepth 5 | sort

FROM gcr.io/distroless/base-debian13:nonroot

COPY --from=tools /rootfs/ /
COPY --from=tools --chown=65532:65532 /rootfs-dirs/ /
COPY --from=builder /out/mongodb-gachi-backup /usr/local/bin/mongodb-gachi-backup

USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/mongodb-gachi-backup"]
