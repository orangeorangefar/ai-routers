FROM --platform=$BUILDPLATFORM node:26-alpine AS frontend-builder

WORKDIR /build
RUN npm install --global corepack@0.36.0 \
    && corepack enable
COPY frontend/package.json frontend/pnpm-lock.yaml ./
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile

COPY ./frontend .
ENV NODE_OPTIONS="--max-old-space-size=4096"
RUN pnpm build

# Copy dist to a stage with the target platform to avoid architecture mismatch
FROM alpine AS frontend-dist
COPY --from=frontend-builder /build/dist /dist

FROM golang:1.27.5-alpine3.24 AS backend-builder

WORKDIR /build

RUN apk add --no-cache git ca-certificates tzdata

COPY go.mod go.sum ./
COPY llm/go.mod llm/go.sum llm/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOTOOLCHAIN=auto go mod download

COPY . .
COPY --from=frontend-dist /dist /build/internal/server/static/dist

ENV GO111MODULE=on \
    CGO_ENABLED=0 \
    GOOS=linux

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOTOOLCHAIN=auto go build \
    -tags=nomsgpack \
    -ldflags "-s -w -X 'github.com/looplj/axonhub/internal/build.Version=$(cat internal/build/VERSION 2>/dev/null || echo dev)' -X 'github.com/looplj/axonhub/internal/build.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)'" \
    -o axonhub \
    ./cmd/axonhub && \
    ./scripts/verify-go-sse-dependency-test.sh && \
    ./scripts/verify-go-sse-dependency.sh ./axonhub

FROM alpine

LABEL org.opencontainers.image.title="AI Routers" \
      org.opencontainers.image.description="AI API gateway based on AxonHub" \
      org.opencontainers.image.source="https://github.com/orangeorangefar/ai-routers" \
      org.opencontainers.image.licenses="Apache-2.0 AND LGPL-3.0-only AND MIT AND OFL-1.1"

RUN apk add --no-cache ca-certificates tzdata
RUN addgroup -S -g 65532 axonhub \
    && adduser -S -D -H -u 65532 -G axonhub axonhub

WORKDIR /app
COPY --from=backend-builder --chown=axonhub:axonhub /build/axonhub /app/axonhub

# License texts and notices that must travel with the binary (see NOTICE).
COPY LICENSE NOTICE /usr/share/doc/ai-routers/
COPY llm/LICENSE llm/COPYING /usr/share/doc/ai-routers/llm/
COPY llm/bedrock/NOTICE /usr/share/doc/ai-routers/llm/bedrock/
COPY frontend/NOTICE /usr/share/doc/ai-routers/frontend/
COPY frontend/public/fonts/OFL.txt /usr/share/doc/ai-routers/frontend/public/fonts/
COPY docs/MODIFIED_UPSTREAM_FILES.md /usr/share/doc/ai-routers/docs/

# Keep root as the image default for backward compatibility with SQLite data
# directories created by older images. Deployments that have prepared writable
# volumes can still opt in to the unprivileged 65532:65532 user.

EXPOSE 8090
ENTRYPOINT ["/app/axonhub"]
