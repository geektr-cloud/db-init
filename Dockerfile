# syntax=docker/dockerfile:1

# BuildKit's predefined HTTP_PROXY, HTTPS_PROXY, NO_PROXY (and lowercase)
# build args are honored by every RUN without being declared here, so callers
# can pass them but no proxy value is baked into the image.

ARG GO_VERSION=1.27

# --- build -----------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build

ARG TARGETOS
ARG TARGETARCH
# Empty keeps the Go default module proxy. Override for restricted networks.
ARG GOPROXY

ENV CGO_ENABLED=0 \
    GOTOOLCHAIN=local \
    GOPROXY=${GOPROXY}

WORKDIR /src

# Dependency layers stay cached until go.mod or go.sum changes.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .

# The dbenv executable is embedded into pg-init by the embed_dbenv build tag,
# so it must be written into the cmd/pg-init package before pg-init compiles.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH \
        go build -trimpath -buildvcs=false -ldflags='-s -w' \
        -o cmd/pg-init/dbenv ./cmd/dbenv && \
    GOOS=$TARGETOS GOARCH=$TARGETARCH \
        go build -trimpath -buildvcs=false -ldflags='-s -w' \
        -tags=embed_dbenv -o /out/pg-init ./cmd/pg-init && \
    GOOS=$TARGETOS GOARCH=$TARGETARCH \
        go build -trimpath -buildvcs=false -ldflags='-s -w' \
        -o /out/pg-proxy ./cmd/pg-proxy

# Scratch images cannot create a writable /outputs for a non-root user, so
# prepare the default OUTPUT_DIR in a small intermediate stage.
FROM build AS runtime-files
RUN install -d -m 0755 -o 65532 -g 65532 /runtime/outputs

# --- pg-init ---------------------------------------------------------------
FROM scratch AS pg-init

ARG IMAGE_SOURCE=https://github.com/geektr-cloud/db-init

LABEL org.opencontainers.image.source="${IMAGE_SOURCE}" \
      org.opencontainers.image.title="db-init pg-init" \
      org.opencontainers.image.description="Initializes a PostgreSQL database and writes the Output Bundle"

COPY --from=build /out/pg-init /pg-init
COPY --from=runtime-files --chown=65532:65532 /runtime/outputs /outputs

# Runs unprivileged. /outputs is pre-created and owned by this user so the
# default OUTPUT_DIR works; when substituting a volume whose root is owned by
# another user, give this UID write access (or run the container as root).
USER 65532:65532

ENTRYPOINT ["/pg-init"]

# --- pg-proxy --------------------------------------------------------------
FROM scratch AS pg-proxy

ARG IMAGE_SOURCE=https://github.com/geektr-cloud/db-init

LABEL org.opencontainers.image.source="${IMAGE_SOURCE}" \
      org.opencontainers.image.title="db-init pg-proxy" \
      org.opencontainers.image.description="Authentication-free PostgreSQL proxy for db-init credentials"

COPY --from=build /out/pg-proxy /pg-proxy

# Unprivileged ports: read-write, read-only, and readiness probe.
EXPOSE 5432 6543 7654

USER 65532:65532

STOPSIGNAL SIGTERM

ENTRYPOINT ["/pg-proxy"]
