# pgvector/pgvector does not publish a pg19 image yet, so build pgvector
# against the PostgreSQL 19 RC image. The alpine postgres image is compiled
# from source, so it ships the server headers pgvector needs.
FROM postgres:19rc2-alpine

ARG PGVECTOR_VERSION=0.8.7

# Build-time only, for apk and the GitHub source download.
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG http_proxy
ARG https_proxy

RUN set -eux; \
    apk add --no-cache --virtual .build-deps build-base curl tar; \
    curl -fsSL "https://github.com/pgvector/pgvector/archive/refs/tags/v${PGVECTOR_VERSION}.tar.gz" -o /tmp/pgvector.tar.gz; \
    mkdir -p /tmp/pgvector; \
    tar -xzf /tmp/pgvector.tar.gz -C /tmp/pgvector --strip-components=1; \
    make -C /tmp/pgvector PG_CONFIG=/usr/local/bin/pg_config with_llvm=no -j"$(nproc)"; \
    make -C /tmp/pgvector PG_CONFIG=/usr/local/bin/pg_config with_llvm=no install; \
    apk del .build-deps; \
    rm -rf /tmp/pgvector /tmp/pgvector.tar.gz
