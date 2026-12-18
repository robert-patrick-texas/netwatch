# Multi-stage non-root image. ICMP needs CAP_NET_RAW at runtime if used.
FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=0.4.0-m4
RUN CGO_ENABLED=0 go build -ldflags "-s -w -X netwatch/internal/buildinfo.Version=${VERSION}" -o /out/netwatch ./cmd/netwatch \
 && file /out/netwatch \
 && mkdir -p /out/data && chown 65532:65532 /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/netwatch /netwatch
COPY --from=build --chown=nonroot:nonroot /out/data /data
USER nonroot:nonroot
VOLUME ["/data"]
EXPOSE 19850
ENTRYPOINT ["/netwatch"]
CMD ["daemon", "--data-dir", "/data", "--http", "0.0.0.0:19850", "--require-auth"]
