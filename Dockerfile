# Multi-stage production Dockerfile for Chartes (https://chartes.ai)
# Bundles the single Go server + Vite/React/shadcn studio + Office (.pptx/.docx) runtimes.

FROM golang:1.23-bookworm AS go-builder
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download || true
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/chartes ./cmd/chartes

FROM node:22-bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/*

WORKDIR /opt/chartes-runtime
COPY runtime/build-react.mjs /opt/chartes-runtime/build-react.mjs
COPY runtime/react-studio/package.json /opt/chartes-runtime/react-studio/package.json
RUN cd /opt/chartes-runtime/react-studio && npm install --no-audit --no-fund
COPY runtime/react-studio/ /opt/chartes-runtime/react-studio/

COPY runtime/office/package.json /opt/chartes-runtime/office/package.json
RUN cd /opt/chartes-runtime/office && npm install --no-audit --no-fund
COPY runtime/office/ /opt/chartes-runtime/office/
COPY runtime/build-pptx.mjs /opt/chartes-runtime/office/build-pptx.mjs
COPY runtime/build-docx.mjs /opt/chartes-runtime/office/build-docx.mjs

COPY --from=go-builder /out/chartes /usr/local/bin/chartes

RUN mkdir -p /data /var/cache/chartes-npm && useradd -r -u 10001 -m app && chown -R app:app /data /var/cache/chartes-npm /opt/chartes-runtime
USER app

ENV CHARTES_RUNTIME_DIR=/opt/chartes-runtime \
    CHARTES_NPM_CACHE=/var/cache/chartes-npm \
    PORT=4200

VOLUME ["/data"]
EXPOSE 4200

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD curl -fsS http://127.0.0.1:${PORT}/health || exit 1

ENTRYPOINT ["/bin/sh", "-c", "exec /usr/local/bin/chartes serve --listen 0.0.0.0:${PORT:-4200} --data /data --public-url \"${PUBLIC_URL:-http://localhost:${PORT:-4200}}\""]
