# ── Stage 1: Builder ─────────────────────────────────────────────────────────
FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder

WORKDIR /build
ENV GOTOOLCHAIN=local

# Check the bundled toolchain against go.mod before downloading dependencies.
COPY go.mod go.sum ./
RUN set -eu; \
    expected="$(awk '$1 == "toolchain" { if (++n == 1 && $2 ~ /^go[0-9]+\.[0-9]+\.[0-9]+$/ && NF == 2) version = $2 } END { if (n == 1) print version }' go.mod)"; \
    if [ -z "$expected" ]; then \
      echo 'Docker Go version: go.mod must declare one exact toolchain patch' >&2; exit 1; \
    fi; \
    actual="$(go env GOVERSION)"; \
    if [ "$actual" != "$expected" ]; then \
      echo "Docker Go version: builder bundles $actual, but go.mod requires $expected" >&2; exit 1; \
    fi
RUN go mod download

# Download Tailwind CSS standalone CLI (no Node/npm required)
RUN apk add --no-cache curl=8.23.0-r0 libstdc++=15.2.0-r5
COPY Makefile ./Makefile
COPY scripts/install-tailwind-docker.sh ./scripts/install-tailwind-docker.sh
RUN sh scripts/install-tailwind-docker.sh docker Makefile /usr/local/bin/tailwindcss

# Build Tailwind CSS
COPY web/static/css/app.css ./web/static/css/app.css
COPY web/static/css/daisyui.mjs ./web/static/css/daisyui.mjs
COPY web/static/css/daisyui-theme.mjs ./web/static/css/daisyui-theme.mjs
COPY web/templates ./web/templates
RUN /usr/local/bin/tailwindcss -i ./web/static/css/app.css \
                               -o ./web/static/css/dist/app.css \
                               --minify

# Compile Go binary
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build \
      -ldflags="-s -w" \
      -o /build/bin/app \
      ./cmd/app

# ── Stage 2: Runtime ─────────────────────────────────────────────────────────
FROM gcr.io/distroless/static@sha256:4c2cd1dee442c9a99924a378c7c126fac8fef14771579ef567c3f2bdd7a5122a

# APP_ENV controls JSON logging, secure cookies, and debug-detail suppression
# (see cmd/app/main.go). Bakes a default into the image via --build-arg
# APP_ENV=production; still overridable at `docker run -e APP_ENV=...`.
ARG APP_ENV=production
ENV APP_ENV=${APP_ENV}

WORKDIR /app

# Create non-root user
# (distroless has uid 65532 as "nonroot"; we use that)
USER 65532:65532

# Copy compiled binary
COPY --from=builder --chown=65532:65532 /build/bin/app ./app

# Copy web assets (templates + static files)
COPY --from=builder --chown=65532:65532 /build/web ./web

EXPOSE 8080

ENTRYPOINT ["./app"]
