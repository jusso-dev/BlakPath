FROM node:22-slim AS frontend
WORKDIR /app
COPY package.json package-lock.json* ./
RUN if [ -f package-lock.json ]; then npm ci --no-audit --no-fund; else npm install --no-audit --no-fund; fi
COPY vite.config.ts tsconfig.json ./
COPY resources ./resources
COPY public ./public
RUN npm run build

FROM rust:1-bookworm AS builder
WORKDIR /app
COPY Cargo.toml Cargo.lock* build.rs ./
COPY src ./src
COPY database ./database
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    --mount=type=cache,target=/usr/local/cargo/git \
    --mount=type=cache,target=/app/target \
    cargo build --release \
    && cp /app/target/release/blakpath /usr/local/bin/blakpath

FROM debian:bookworm-slim AS runtime
ARG APP_REVISION=local
LABEL org.opencontainers.image.revision="${APP_REVISION}"
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl libssl3 procps \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=builder /usr/local/bin/blakpath /usr/local/bin/blakpath
COPY --from=frontend /app/public ./public
COPY resources/views ./resources/views
COPY deployment/homelab/entrypoint.sh /usr/local/bin/blakpath-entrypoint
RUN chmod +x /usr/local/bin/blakpath-entrypoint \
    && mkdir -p /app/storage/app/private/evidence /app/storage/app/private/quarantine /app/storage/app/private/certificates /app/storage/app/private/exports /app/storage/app/public /app/storage/logs /app/storage/framework/sessions /app/storage/framework/cache
ENV APP_ENV=production
ENV APP_REVISION=${APP_REVISION}
ENV SERVER_HOST=0.0.0.0
ENV SERVER_PORT=8000
EXPOSE 8000
ENTRYPOINT ["/usr/local/bin/blakpath-entrypoint"]
CMD []
