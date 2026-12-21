BINARY  := gollmd
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
# -trimpath removes local paths from the binary.
BUILD   := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"
PKG     := ./cmd/gollmd

.PHONY: build test check dist hooks

build:
	$(BUILD) -o dist/$(BINARY) $(PKG)

test:
	go test -race ./...

check:
	test -z "$$(gofmt -l .)"
	go vet ./...
	go test -race ./...

dist:
	GOOS=linux GOARCH=arm GOARM=7 $(BUILD) -o dist/$(BINARY)-linux-armv7 $(PKG)
	GOOS=linux GOARCH=arm64 $(BUILD) -o dist/$(BINARY)-linux-arm64 $(PKG)
	GOOS=linux GOARCH=amd64 $(BUILD) -o dist/$(BINARY)-linux-amd64 $(PKG)
	GOOS=darwin GOARCH=arm64 $(BUILD) -o dist/$(BINARY)-darwin-arm64 $(PKG)
	GOOS=windows GOARCH=amd64 $(BUILD) -o dist/$(BINARY)-windows-amd64.exe $(PKG)

hooks:
	uvx prek install
