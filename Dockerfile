# syntax=docker/dockerfile:1.7

# Must satisfy go.mod's `go` directive: the builder runs with
# GOTOOLCHAIN=local, so a builder older than go.mod fails `go mod download`
# outright rather than fetching a newer toolchain.
ARG GO_VERSION=1.26.3
FROM golang:${GO_VERSION}-alpine AS builder

WORKDIR /src
RUN apk add --no-cache git ca-certificates

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN mkdir -p /out

ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown

RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags "-s -w \
      -X github.com/szymonrychu/tatara-chat/internal/version.Version=${VERSION} \
      -X github.com/szymonrychu/tatara-chat/internal/version.Commit=${COMMIT} \
      -X github.com/szymonrychu/tatara-chat/internal/version.Date=${DATE}" \
    -o /out/tatara-chat \
    ./cmd/tatara-chat

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/tatara-chat /tatara-chat
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/tatara-chat"]
