FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/clickhouse-mcp \
    ./cmd/clickhouse-mcp

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/clickhouse-mcp /usr/local/bin/clickhouse-mcp

USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/clickhouse-mcp"]
