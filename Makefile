.PHONY: all web build test contract-test cross-build package-openlist package-pan115 clean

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
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin ./cmd/pan115-plugin

test:
	go test -v -skip TestScale100kItemsAnd1000ProgressUpdates ./...

contract-test:
	go run ./cmd/yijie contract-test

cross-build: web
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yijie ./cmd/yijie
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-plugin ./cmd/example-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-l2-plugin ./cmd/example-l2-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./cmd/openlist-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin ./cmd/pan115-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/yijie-arm64 ./cmd/yijie
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-plugin-arm64 ./cmd/example-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/example-l2-plugin-arm64 ./cmd/example-l2-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-arm64 ./cmd/openlist-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-arm64 ./cmd/pan115-plugin

package-openlist:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./cmd/openlist-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-arm64 ./cmd/openlist-plugin
	./bin/openlist-plugin --print-manifest > dist/manifest.json
	tar -czf dist/yijie-openlist-bridge-0.4.0-linux-amd64.tar.gz -C dist manifest.json -C ../bin openlist-plugin
	cp bin/openlist-plugin-arm64 dist/openlist-plugin
	tar -czf dist/yijie-openlist-bridge-0.4.0-linux-arm64.tar.gz -C dist manifest.json openlist-plugin
	rm -f dist/manifest.json dist/openlist-plugin

package-pan115:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin ./cmd/pan115-plugin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-arm64 ./cmd/pan115-plugin
	./bin/pan115-plugin --print-manifest > dist/manifest.json
	tar -czf dist/yijie-pan115-storage-0.2.0-linux-amd64.tar.gz -C dist manifest.json -C ../bin pan115-plugin
	cp bin/pan115-plugin-arm64 dist/pan115-plugin
	tar -czf dist/yijie-pan115-storage-0.2.0-linux-arm64.tar.gz -C dist manifest.json pan115-plugin
	rm -f dist/manifest.json dist/pan115-plugin

clean:
	rm -rf bin dist
