FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY modules/reference/backend/go.mod modules/reference/backend/go.sum ./
RUN go mod download
COPY modules/reference/backend/ ./modules/reference/backend/
WORKDIR /src/modules/reference/backend
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/reference-backend ./cmd/reference-backend

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/reference-backend /reference-backend
COPY modules/reference/backend/migrations/ /app/migrations/
ENV MIGRATION_PATH=/app/migrations/001_messages.sql
USER nonroot:nonroot
EXPOSE 8081
ENTRYPOINT ["/reference-backend"]
