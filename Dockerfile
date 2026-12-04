# Build stage: image already present on the homelab.
FROM docker.io/library/golang:1.26-bookworm AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-trimpath

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN go build -ldflags="-s -w" -o /out/api ./cmd/api \
 && go build -ldflags="-s -w" -o /out/trainer ./cmd/trainer

# Runtime stage: small, non-root. The binary is static, so any base works;
# swap for the golang image if you want to avoid pulling debian-slim.
FROM docker.io/library/debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --home-dir /app --shell /usr/sbin/nologin smartdesk \
 && mkdir -p /app/data/uploads && chown -R smartdesk /app

WORKDIR /app
COPY --from=build /out/api /out/trainer /usr/local/bin/
USER smartdesk
ENV HTTP_ADDR=:8080 STORAGE_DIR=/app/data/uploads
EXPOSE 8080
VOLUME ["/app/data/uploads"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/usr/local/bin/api", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/api"]
