FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY contracts/node-auth/go.mod contracts/node-auth/go.sum ./contracts/node-auth/
COPY contracts/node-auth/v1/ ./contracts/node-auth/v1/
COPY services/gateway/go.mod services/gateway/go.sum ./services/gateway/
WORKDIR /src/services/gateway
RUN go mod download
COPY services/gateway/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/gateway ./cmd/gateway

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/gateway /gateway
COPY docs/module-contract/manifest.schema.json /app/docs/module-contract/manifest.schema.json
# The reference module as an unpacked bundle. Its manifest.sig belongs to the installation and is
# mounted next to manifest.json at runtime, together with the trust anchor.
COPY modules/reference/manifest.json /app/modules/reference/manifest.json
COPY modules/reference/backend/migrations/ /app/modules/reference/backend/migrations/
# cosign verifies Sigstore signatures of module manifests and images.
COPY --from=ghcr.io/sigstore/cosign/cosign:v3.1.6@sha256:7d08ec40d6f6fd9ced81a498c367ee6d4dd90d73218f58a791f78661bdbef769 /ko-app/cosign /usr/local/bin/cosign
ENV MODULE_REFERENCE_BUNDLE_DIR=/app/modules/reference \
    MODULE_TRUSTED_PUBLIC_KEY_PATH=/etc/platform/trust-anchor.pub \
    COSIGN_BINARY=/usr/local/bin/cosign
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/gateway"]
