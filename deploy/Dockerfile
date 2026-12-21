# Multi-stage non-root image. ICMP needs CAP_NET_RAW at runtime if used.
FROM golang:1.27-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The version comes from --build-arg VERSION, else the VERSION file, else the
# default in internal/buildinfo.
ARG VERSION=
RUN v="${VERSION:-$(cat VERSION 2>/dev/null || true)}" \
 && CGO_ENABLED=0 go build -ldflags "-s -w${v:+ -X netwatch/internal/buildinfo.Version=$v}" -o /out/netwatch ./cmd/netwatch \
 && mkdir -p /out/data && chown 65532:65532 /out/data

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/netwatch /netwatch
COPY --from=build --chown=nonroot:nonroot /out/data /data
USER nonroot:nonroot
VOLUME ["/data"]
EXPOSE 19850
ENTRYPOINT ["/netwatch"]
CMD ["daemon", "--data-dir", "/data", "--http", "0.0.0.0:19850", "--require-auth"]
