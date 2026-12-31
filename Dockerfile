FROM golang:1.24-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_DATE=unknown

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE} -X main.dirty=false" \
    -o /out/kanband ./cmd/kanband

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -g 10001 -S kanban \
    && adduser -u 10001 -S -G kanban -h /var/lib/kanban kanban \
    && mkdir -p /var/lib/kanban/cache /etc/kanban \
    && chown -R kanban:kanban /var/lib/kanban

COPY --from=builder /out/kanband /usr/local/bin/kanband

USER 10001:10001
WORKDIR /var/lib/kanban

ENV KANBAN_LISTEN_ADDR=0.0.0.0:3584 \
    KANBAN_CACHE_DIR=/var/lib/kanban/cache

EXPOSE 3584

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:3584/healthz >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/kanband"]
CMD ["--config", "/etc/kanban/server.json", "--sync-on-start=false"]
