.PHONY: all web build test contract-test cross-build clean

GIT_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
BUILD_TIME := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X yijie/internal/config.GitCommit=$(GIT_COMMIT) -X yijie/internal/config.BuildTime=$(BUILD_TIME)

all: web build

web:
	npm run build --prefix web

build: web
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yijie ./cmd/yijie
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-plugin ./cmd/example-plugin
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-l2-plugin ./cmd/example-l2-plugin
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./cmd/openlist-plugin

test:
	go test -v -skip TestScale100kItemsAnd1000ProgressUpdates ./...

contract-test:
	go run ./cmd/yijie contract-test

cross-build: web
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yijie ./cmd/yijie
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-plugin ./cmd/example-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-l2-plugin ./cmd/example-l2-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./cmd/openlist-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yijie-arm64 ./cmd/yijie
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-plugin-arm64 ./cmd/example-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-l2-plugin-arm64 ./cmd/example-l2-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-arm64 ./cmd/openlist-plugin

clean:
	rm -rf bin dist
