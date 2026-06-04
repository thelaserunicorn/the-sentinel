# syntax=docker/dockerfile:1.7
#
# Multi-stage build for the-sentinel.
#
# Stage 1: tailwind   – compile a minimal TailwindCSS bundle from the
#                       templates so the runtime image carries no
#                       Node.js, no npm, and no source CSS.
# Stage 2: go-builder – produce a static, stripped Go binary.
# Stage 3: runtime    – scratch + ca-certificates, nothing else.

ARG TAILWIND_VERSION=3.4.13

# ---------------------------------------------------------------------------
# Stage 1: build the CSS
# ---------------------------------------------------------------------------
FROM node:20-alpine AS tailwind
ARG TAILWIND_VERSION
WORKDIR /src
# Standalone CLI = one binary, no npm install. We pin the version via ARG
# above so it's easy to bump.
ADD --chmod=755 https://github.com/tailwindlabs/tailwindcss/releases/download/v${TAILWIND_VERSION}/tailwindcss-linux-x64 /usr/local/bin/tailwindcss
COPY tailwind.config.js ./
COPY web/static/src/input.css ./web/static/src/input.css
COPY web/templates ./web/templates
RUN tailwindcss \
      -c ./tailwind.config.js \
      -i ./web/static/src/input.css \
      -o /out/app.css \
      --minify

# ---------------------------------------------------------------------------
# Stage 2: build the Go binary
# ---------------------------------------------------------------------------
FROM golang:1.25-alpine AS go-builder
WORKDIR /src
# Cache module downloads as a separate layer.
COPY go.mod go.sum ./
RUN go mod download
# Now copy the rest and build a static, stripped binary.
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build \
      -trimpath \
      -ldflags="-s -w" \
      -o /out/sentinel \
      ./cmd/server

# ---------------------------------------------------------------------------
# Stage 3: minimal runtime
# ---------------------------------------------------------------------------
# scratch is the smallest possible base. We add ca-certificates so HTTPS
# probes to real-world sites work out of the box.
FROM scratch AS runtime
COPY --from=golang:1.25-alpine /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=go-builder /out/sentinel /sentinel
COPY --from=tailwind  /out/app.css   /web/static/css/app.css
COPY web/templates /web/templates

# Sentinel defaults: store the DB in /data so docker-compose can mount a
# named volume there. Port 8080 matches docker-compose.yml.
ENV SENTINEL_DB=/data/sentinel.db
ENV SENTINEL_ADDR=:8080
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["/sentinel"]
