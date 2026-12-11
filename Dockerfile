# ── Stage 1: Builder ─────────────────────────────────────────────────────────
FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder

WORKDIR /build

# Download dependencies first (layer cache)
COPY go.mod go.sum ./
RUN go mod download

# Download Tailwind CSS standalone CLI (no Node/npm required)
RUN apk add --no-cache curl libstdc++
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
FROM gcr.io/distroless/static:latest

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
