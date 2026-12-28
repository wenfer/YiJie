.PHONY: all web build test contract-test cross-build clean

GIT_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
BUILD_TIME := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X yijie/internal/config.GitCommit=$(GIT_COMMIT) -X yijie/internal/config.BuildTime=$(BUILD_TIME)

all: web build

web:
	@if [ ! -d web/node_modules ]; then npm ci --prefix web; fi
	npm run build --prefix web

build: web
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yijie ./cmd/yijie
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-v2-plugin ./cmd/example-v2-plugin

# 必须先构建 web/dist（web/embed.go //go:embed all:dist），干净克隆才可通过编译；门禁与 CI 对齐
RACE_PKGS := ./internal/kernel ./internal/organize ./internal/library ./internal/transcode ./internal/sandbox

test: web
	go vet ./...
	go test -race -count=1 -timeout 20m $(RACE_PKGS)
	go test -count=1 -timeout 15m -skip TestScale100kItemsAnd1000ProgressUpdates ./...

# R-M18: 契约自检与 CI 门禁一致，同样在 -race 下运行，覆盖 jellyfin/delivery 并发路径
contract-test: web
	go run -race ./cmd/yijie contract-test

cross-build: web
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yijie ./cmd/yijie
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-v2-plugin ./cmd/example-v2-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yijie-arm64 ./cmd/yijie
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-v2-plugin-arm64 ./cmd/example-v2-plugin

clean:
	rm -rf bin dist
