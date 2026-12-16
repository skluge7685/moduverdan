FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY contracts/node-auth/go.mod contracts/node-auth/go.sum ./contracts/node-auth/
COPY contracts/node-auth/v1/ ./contracts/node-auth/v1/
COPY services/node-manager/go.mod services/node-manager/go.sum ./services/node-manager/
WORKDIR /src/services/node-manager
RUN go mod download
COPY services/node-manager/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/node-manager ./cmd/node-manager

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/node-manager /node-manager
# Bootstrap bundle, laid out like the repository root (see enroll/install.go bundlePaths).
COPY scripts/k3s /bundle/scripts/k3s
COPY deploy/k3s /bundle/deploy/k3s
COPY services/node-manager/internal/preflight/host-preflight.sh /bundle/services/node-manager/internal/preflight/host-preflight.sh
USER nonroot:nonroot
ENTRYPOINT ["/node-manager"]
