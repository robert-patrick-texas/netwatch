# Minimal non-root image (M1 scaffold; full release hardening in M4).
FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -ldflags "-s -w" -o /out/netwatch ./cmd/netwatch

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/netwatch /netwatch
USER nonroot:nonroot
VOLUME ["/data"]
EXPOSE 19850
ENTRYPOINT ["/netwatch", "daemon", "--data-dir", "/data", "--http", "0.0.0.0:19850"]
