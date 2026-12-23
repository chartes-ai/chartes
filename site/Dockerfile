# Dedicated Dockerfile for the Chartes landing page & waitlist service (https://chartes.ai).
# Build context is the site/ directory so it stays completely independent from the root Chartes app Dockerfile.

FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY server/go.mod ./
COPY server/main.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/chartes-site .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates curl
WORKDIR /srv
COPY --from=builder /out/chartes-site /usr/local/bin/chartes-site
COPY index.html /srv/public/index.html
COPY llms.txt /srv/public/llms.txt
COPY AGENTS.md /srv/public/AGENTS.md
COPY SKILL.md /srv/public/SKILL.md
COPY media/ /srv/public/media/
RUN mkdir -p /data

ENV PORT=8080 \
    SITE_DIR=/srv/public \
    WAITLIST_FILE=/data/waitlist.jsonl

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD curl -fsS http://127.0.0.1:${PORT}/health || exit 1

ENTRYPOINT ["/usr/local/bin/chartes-site"]
