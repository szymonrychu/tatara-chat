SHELL := /usr/bin/env bash
.SHELLFLAGS := -eu -o pipefail -c

REGISTRY ?= harbor.szymonrichert.pl
IMAGE_NAME ?= containers/tatara-chat
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

IMAGE_REF := $(REGISTRY)/$(IMAGE_NAME):$(VERSION)

# Use helm from the mise shim (pinned to 4.2.1 in .mise.toml).
HELM_BIN := helm
HELM_UNITTEST_BIN := helm

.PHONY: all lint test build image chart-lint chart-test tidy fmt clean ci

all: lint test build

tidy:
	go mod tidy

fmt:
	gofmt -s -w .
	goimports -w -local github.com/szymonrychu/tatara-chat .

lint:
	golangci-lint run ./... || [ $$? -eq 5 ]

test:
	go test ./... -race -count=1

build:
	CGO_ENABLED=0 go build \
		-trimpath \
		-ldflags "-s -w \
		  -X github.com/szymonrychu/tatara-chat/internal/version.Version=$(VERSION) \
		  -X github.com/szymonrychu/tatara-chat/internal/version.Commit=$(COMMIT) \
		  -X github.com/szymonrychu/tatara-chat/internal/version.Date=$(DATE)" \
		-o bin/tatara-chat \
		./cmd/tatara-chat

image:
	docker buildx build \
		--platform=linux/amd64 \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg DATE=$(DATE) \
		-t $(IMAGE_REF) \
		--load \
		.

chart-lint:
	$(HELM_BIN) lint charts/tatara-chat

chart-test:
	$(HELM_UNITTEST_BIN) unittest charts/tatara-chat

ci: lint test

clean:
	rm -rf bin dist
