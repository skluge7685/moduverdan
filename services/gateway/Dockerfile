FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY services/gateway/go.mod services/gateway/go.sum ./
RUN go mod download
COPY services/gateway/ ./services/gateway/
WORKDIR /src/services/gateway
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/gateway ./cmd/gateway

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/gateway /gateway
COPY docs/module-contract/manifest.schema.json /app/docs/module-contract/manifest.schema.json
COPY modules/reference/manifest.json /app/modules/reference/manifest.json
# Signature and trust anchor belong to the installation and are mounted at runtime.
ENV MODULE_SIGNATURE_PATH=/etc/moduverdan/manifest.sig \
    MODULE_TRUSTED_PUBLIC_KEY_PATH=/etc/moduverdan/trust-anchor.pub
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/gateway"]
