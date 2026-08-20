# Build stage.
#
# The build context is apps/api (the Railway service's root directory), so the Go module is
# self-contained here and nothing from the pnpm workspace is copied in.
FROM golang:1.26-alpine AS build

WORKDIR /src

# Dependencies are copied first so a source-only change reuses the cached download layer.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev

# CGO is off so the result is a static binary that runs on a distroless base.
# -trimpath keeps build-host paths out of stack traces, which otherwise leak the
# filesystem layout into error-level logs.
ENV CGO_ENABLED=0 GOOS=linux
RUN go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/api ./cmd/api && \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/worker ./cmd/worker && \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/migrate ./cmd/migrate && \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/telegram-dispatcher ./cmd/telegram-dispatcher

# Run stage.
#
# All four binaries ship in one image so the API service, the worker service, the
# telegram-dispatcher service, and the migration step deploy from a single build. Each
# Railway service overrides the start command.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/api /usr/local/bin/api
COPY --from=build /out/worker /usr/local/bin/worker
COPY --from=build /out/migrate /usr/local/bin/migrate
COPY --from=build /out/telegram-dispatcher /usr/local/bin/telegram-dispatcher

# Distroless nonroot runs as uid 65532. Nothing here writes to the filesystem; migrations
# are embedded in the binary.
USER nonroot:nonroot

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/api"]
