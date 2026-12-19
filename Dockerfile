# Image versions match the ones already on the homelab Portainer:
#   docker.io/library/golang:1.26-bookworm  (build)
#   docker.io/library/alpine:3.23           (runtime)
# The database image there is postgres:16-bookworm; CI tests against the same tag.

FROM docker.io/library/golang:1.26-bookworm AS build
WORKDIR /src
# Static binary; timetzdata embeds time zones so the runtime needs no tzdata package.
ENV CGO_ENABLED=0 GOFLAGS=-trimpath

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN go build -tags timetzdata -ldflags="-s -w" -o /out/api ./cmd/api \
 && go build -tags timetzdata -ldflags="-s -w" -o /out/trainer ./cmd/trainer

FROM docker.io/library/alpine:3.23
# Root certificates come from the build stage so no `apk add` (network) is needed here.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
RUN addgroup -S -g 10001 smartdesk \
 && adduser -S -u 10001 -G smartdesk -h /app -s /sbin/nologin smartdesk \
 && mkdir -p /app/data/uploads \
 && chown -R smartdesk:smartdesk /app

WORKDIR /app
COPY --from=build /out/api /out/trainer /usr/local/bin/
USER smartdesk
ENV HTTP_ADDR=:8080 STORAGE_DIR=/app/data/uploads
EXPOSE 8080
VOLUME ["/app/data/uploads"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/usr/local/bin/api", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/api"]
