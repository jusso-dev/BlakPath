# syntax=docker/dockerfile:1.7

###############################################################################
# BlakPath production images — multi-stage build for the Go API/SPA server
# (chi/pgx/asynq), Vite React 19 SPA, and Go background worker.
#
# Stages:
#   backend-build  - compile static Go binaries (blakpath-server, blakpath-worker)
#   frontend-build - build Vite React 19 SPA static bundle (frontend/dist)
#   ops-build      - bundle one-shot Node ops scripts (migrate, release-check,
#                    seed, invite-first-admin, provision-organisation) via esbuild
#   runtime        - minimal Alpine + Node base (no npm, corepack, yarn, pnpm,
#                    tsx, vitest, or eslint) with tini, curl, ca-certificates
#   runner         - non-root web server image (Go blakpath-server + SPA dist)
#   worker         - non-root worker image (Go blakpath-worker + ops bundles)
#
# Security posture:
#   - Non-root user (uid 1001) in every runtime stage.
#   - No secrets are baked in; all config is injected at runtime via env_file /
#     secret manager (see docker-compose.prod.example.yml).
#   - Zero package managers or devDependencies (pnpm/npm/tsx/vitest/eslint) in
#     either production runtime image.
#   - tini as PID 1 for correct SIGTERM propagation -> graceful shutdown.
###############################################################################

# Pinned toolchains. Keep NODE_VERSION in sync with .nvmrc, package.json,
# Dockerfile.dev, and CI workflows. Keep GO_VERSION in sync with backend/go.mod.
ARG NODE_VERSION=24.24.0
ARG GO_VERSION=1.26.12

###############################  backend-build  ###############################
FROM golang:${GO_VERSION}-alpine AS backend-build
WORKDIR /src/backend

COPY backend/go.mod backend/go.sum ./
RUN --mount=type=cache,id=gomod,target=/go/pkg/mod \
  go mod download

COPY backend/ ./
RUN --mount=type=cache,id=gomod,target=/go/pkg/mod \
  --mount=type=cache,id=gobuild,target=/root/.cache/go-build \
  CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/blakpath-server ./cmd/server \
  && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/blakpath-worker ./cmd/worker

##############################  frontend-build  ###############################
FROM node:${NODE_VERSION}-alpine AS frontend-build
ENV PNPM_HOME=/pnpm
ENV PATH="${PNPM_HOME}:${PATH}"
RUN corepack enable && corepack prepare pnpm@9.12.0 --activate
WORKDIR /src/frontend

COPY frontend/package.json frontend/pnpm-lock.yaml ./
RUN --mount=type=cache,id=pnpm-frontend,target=/pnpm/store \
  pnpm install --frozen-lockfile

COPY frontend/ ./
RUN pnpm build

#################################  ops-build  #################################
# Bundles one-shot Kubernetes Job scripts (migrate, release-check, seed,
# invite-first-admin, provision-organisation) into self-contained CommonJS files
# so runtime images never ship pnpm, tsx, vitest, eslint, or node_modules.
FROM node:${NODE_VERSION}-alpine AS ops-build
ENV PNPM_HOME=/pnpm
ENV PATH="${PNPM_HOME}:${PATH}"
RUN corepack enable && corepack prepare pnpm@9.12.0 --activate
WORKDIR /app

COPY package.json pnpm-lock.yaml .npmrc .pnpmfile.cjs ./
RUN --mount=type=cache,id=pnpm,target=/pnpm/store \
  pnpm install --frozen-lockfile

COPY tsconfig.json drizzle.config.ts ./
COPY src ./src
COPY scripts ./scripts
COPY certs ./certs

RUN ESBUILD="$(find node_modules/.pnpm -path '*/node_modules/esbuild/bin/esbuild' -type f | sort | tail -1)" \
  && test -n "$ESBUILD" \
  && "$ESBUILD" src/db/migrate.ts \
    --bundle --platform=node --target=node24 --format=cjs --outfile=/out/migrate.cjs \
  && "$ESBUILD" src/db/seeds/index.ts \
    --bundle --platform=node --target=node24 --format=cjs --external:@node-rs/argon2 --outfile=/out/seed.cjs \
  && "$ESBUILD" scripts/invite-first-admin.ts \
    --bundle --platform=node --target=node24 --format=cjs --external:@node-rs/argon2 --outfile=/out/invite-first-admin.cjs \
  && "$ESBUILD" scripts/provision-organisation.ts \
    --bundle --platform=node --target=node24 --format=cjs --external:@node-rs/argon2 --outfile=/out/provision-organisation.cjs \
  && node scripts/build-release-check.mjs \
  && cp dist/release-check/release-check.cjs /out/release-check.cjs \
  && cp dist/release-check/production-readiness.cjs /out/production-readiness.cjs \
  && cp dist/release-check/migration-url.cjs /out/migration-url.cjs

###################################  runtime  #################################
# Minimal runtime base. Keeps only the Node binary for one-shot ops Job bundles
# (migrate.cjs, release-check.cjs, seed.cjs, etc.); removes npm, Corepack,
# Yarn, and all package manager trees.
FROM node:${NODE_VERSION}-alpine AS runtime
# Set OS_REFRESH to a new value (CI uses the run id) to re-run the upgrade
# instead of reusing a cached layer. Unset, the build behaves as before.
ARG OS_REFRESH=
RUN apk upgrade --no-cache \
  && apk add --no-cache tini curl ca-certificates
RUN rm -rf /usr/local/lib/node_modules/npm \
    /usr/local/lib/node_modules/corepack \
    /opt/yarn* \
  && rm -f /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack \
    /usr/local/bin/yarn /usr/local/bin/yarnpkg
WORKDIR /app

####################################  runner  #################################
FROM runtime AS runner
ENV NODE_ENV=production
ENV PORT=3000
ENV FRONTEND_DIST_DIR=/app/frontend/dist
WORKDIR /app

RUN addgroup -S -g 1001 blakpath \
  && adduser -S -u 1001 -G blakpath blakpath

COPY --from=backend-build --chown=blakpath:blakpath /out/blakpath-server ./blakpath-server
COPY --from=frontend-build --chown=blakpath:blakpath /src/frontend/dist ./frontend/dist
COPY --from=ops-build --chown=blakpath:blakpath /out/migrate.cjs ./migrate.cjs
COPY --from=ops-build --chown=blakpath:blakpath /app/src/db/migrations ./migrations
COPY --from=ops-build --chown=blakpath:blakpath /app/certs/rds-global-bundle.pem ./certs/rds-global-bundle.pem
COPY --from=ops-build --chown=blakpath:blakpath /out/release-check.cjs ./release-check.cjs
COPY --from=ops-build --chown=blakpath:blakpath /out/production-readiness.cjs ./production-readiness.cjs
COPY --from=ops-build --chown=blakpath:blakpath /out/migration-url.cjs ./migration-url.cjs

USER blakpath
EXPOSE 3000

# Process liveness only. Dependency failure is readiness (/api/ready), not a
# container restart — otherwise a short RDS or Redis blip restarts the web tier.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD curl -fsS "http://127.0.0.1:${PORT}/api/live" || exit 1

# tini as PID 1 -> forwards SIGTERM to blakpath-server -> graceful HTTP drain.
ENTRYPOINT ["/sbin/tini", "--"]
CMD ["/app/blakpath-server"]

####################################  worker  #################################
# Minimal Go Asynq worker runtime. Zero pnpm, npm, tsx, vitest, eslint, or
# node_modules. Bundles one-shot admin Jobs (seed, invite-admin, provision)
# alongside the Go worker binary and release-check gate.
FROM runtime AS worker
ENV NODE_ENV=production
# Selects DATABASE_WORKER_POOL_MAX. The web image leaves this unset (web pool).
ENV BLAKPATH_PROCESS=worker
WORKDIR /app

RUN addgroup -S -g 1001 blakpath \
  && adduser -S -u 1001 -G blakpath worker

COPY --from=backend-build --chown=worker:blakpath /out/blakpath-worker ./blakpath-worker
COPY --from=ops-build --chown=worker:blakpath /app/certs/rds-global-bundle.pem ./certs/rds-global-bundle.pem
COPY --from=ops-build --chown=worker:blakpath /out/release-check.cjs ./release-check.cjs
COPY --from=ops-build --chown=worker:blakpath /out/production-readiness.cjs ./production-readiness.cjs
COPY --from=ops-build --chown=worker:blakpath /out/migration-url.cjs ./migration-url.cjs
COPY --from=ops-build --chown=worker:blakpath /out/seed.cjs ./seed.cjs
COPY --from=ops-build --chown=worker:blakpath /out/invite-first-admin.cjs ./invite-first-admin.cjs
COPY --from=ops-build --chown=worker:blakpath /out/provision-organisation.cjs ./provision-organisation.cjs

USER worker

# Verifies the Redis-backed worker heartbeat file in /tmp is fresh.
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
  CMD ["/app/blakpath-worker", "--healthcheck"]

# tini as PID 1 -> forwards SIGTERM directly to blakpath-worker -> graceful drain.
ENTRYPOINT ["/sbin/tini", "--"]
CMD ["/app/blakpath-worker"]
