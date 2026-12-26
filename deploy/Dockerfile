# Build the pluggable YDB state store component image.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o /out/daprd-ydb ./cmd/daprd-ydb
RUN mkdir /out/sockets

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/daprd-ydb /daprd-ydb
# Pre-create the sockets folder owned by the image's nonroot user (65532): Docker
# copies this ownership onto a fresh named volume, which would otherwise be root-owned.
COPY --from=build --chown=65532:65532 /out/sockets /tmp/dapr-components-sockets
# The Dapr sidecar discovers the component via the shared sockets folder.
# Set both the modern (plural, used by daprd/docs) and the SDK (singular, read by
# components-go-sdk v0.3.0) variable names so a custom path stays in sync.
ENV DAPR_COMPONENTS_SOCKETS_FOLDER=/tmp/dapr-components-sockets \
    DAPR_COMPONENT_SOCKETS_FOLDER=/tmp/dapr-components-sockets
ENTRYPOINT ["/daprd-ydb"]
