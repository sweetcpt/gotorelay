# GotoBot core image. Python Monitor/Showroom/Streamlink stay separate services.
FROM golang:1.26-bookworm AS build
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /src
COPY apps/gotobot/go.mod apps/gotobot/go.sum ./
RUN go mod download
COPY apps/gotobot/ ./
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/gotobot ./cmd/gotobot \
    && CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/gotorelay-data ./cmd/gotorelay-data

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system gotobot \
    && useradd --system --gid gotobot --home-dir /app --shell /usr/sbin/nologin gotobot \
    && mkdir -p /app /data \
    && chown -R gotobot:gotobot /app /data
WORKDIR /app
COPY --from=build --chown=gotobot:gotobot /out/gotobot /out/gotorelay-data /app/
ENV GOTORELAY_DATA_DIR=/data
VOLUME ["/data"]
EXPOSE 8765 8766
USER gotobot:gotobot
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["bash", "-ec", "exec 3<>/dev/tcp/127.0.0.1/8765; printf 'GET /health HTTP/1.1\\r\\nHost: localhost\\r\\nConnection: close\\r\\n\\r\\n' >&3; grep -q '\"ok\":true' <&3"]
ENTRYPOINT ["/app/gotobot"]
CMD ["-config", "/data/config/config.yaml"]
