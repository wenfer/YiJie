//go:build linux

package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/sdk/plugin"
)

var exampleManifest = plugin.Manifest{
	ID:              "example-storage",
	Name:            "YiJie 示例网盘适配器",
	Version:         "0.1.0",
	ContractVersion: plugin.CurrentContractVersion,
	Entrypoint:      "example-plugin",
	Description:     "官方 L1 存储适配器示例插件，支持 ListDir 分页与 GetPlayURL 的 redirect/proxy 调试。",
	Capabilities:    []string{"L1.ListDir", "L1.GetPlayURL"},
	ConfigSchema: []plugin.ConfigField{
		{Key: "base_url", Label: "测试媒体服务地址", Type: "string", Required: true, Default: "http://127.0.0.1:18080", Description: "受控 HTTP 源地址"},
		{Key: "cookie", Label: "示例 Cookie 凭据", Type: "secret", Required: false, Description: "用于验证 proxy 模式与日志脱敏"},
		{Key: "mode", Label: "默认投递模式", Type: "string", Required: false, Default: "redirect", Description: "redirect 或 proxy"},
		{Key: "ttl_sec", Label: "直链有效期(秒)", Type: "number", Required: false, Default: "300"},
	},
	Permissions: plugin.Permissions{
		NetworkDomains: []string{"127.0.0.1", "localhost", "*.example.com"},
	},
}

type exampleAdapter struct {
	mu  sync.RWMutex
	cfg map[string]string
}

func (a *exampleAdapter) Configure(_ context.Context, cfg map[string]string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg = make(map[string]string, len(cfg))
	for k, v := range cfg {
		a.cfg[k] = v
	}
	return nil
}

func (a *exampleAdapter) Health(_ context.Context) (bool, string) {
	return true, "ok"
}

func (a *exampleAdapter) ListDir(_ context.Context, req plugin.ListDirRequest) (*plugin.ListDirResponse, error) {
	all := []plugin.DirEntry{
		{FileID: "movies/Inception.2010.mp4", Name: "Inception.2010.mp4", IsDir: false, SizeBytes: 1024 * 1024 * 1200, ModifiedUnix: 1700000000},
		{FileID: "movies/Matrix.1999.mkv", Name: "Matrix.1999.mkv", IsDir: false, SizeBytes: 1024 * 1024 * 980, ModifiedUnix: 1700000100},
		{FileID: "shows/DemoShow.S01E01.mp4", Name: "DemoShow.S01E01.mp4", IsDir: false, SizeBytes: 1024 * 1024 * 450, ModifiedUnix: 1700000200},
	}

	var filtered []plugin.DirEntry
	prefix := strings.TrimPrefix(req.Path, "/")
	for _, e := range all {
		if prefix == "" || strings.HasPrefix(e.FileID, prefix) {
			filtered = append(filtered, e)
		}
	}

	pageSize := int(req.PageSize)
	if pageSize <= 0 {
		pageSize = 2
	}
	offset := 0
	if req.Cursor != "" {
		if v, err := strconv.Atoi(req.Cursor); err == nil && v >= 0 {
			offset = v
		}
	}
	if offset >= len(filtered) {
		return &plugin.ListDirResponse{Entries: []plugin.DirEntry{}, HasMore: false}, nil
	}
	end := offset + pageSize
	hasMore := false
	nextCursor := ""
	if end < len(filtered) {
		hasMore = true
		nextCursor = strconv.Itoa(end)
	} else {
		end = len(filtered)
	}

	return &plugin.ListDirResponse{
		Entries:    filtered[offset:end],
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (a *exampleAdapter) GetPlayURL(_ context.Context, req plugin.GetPlayURLRequest) (*plugin.GetPlayURLResponse, error) {
	a.mu.RLock()
	cfg := a.cfg
	a.mu.RUnlock()

	baseURL := strings.TrimRight(cfg["base_url"], "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:18080"
	}
	target := fmt.Sprintf("%s/%s", baseURL, strings.TrimLeft(path.Clean("/"+req.FileID), "/"))

	if err := plugin.CheckNetworkPermission(exampleManifest.Permissions, target); err != nil {
		return nil, err
	}

	mode := cfg["mode"]
	if mode != "proxy" {
		mode = "redirect"
	}
	ttl := 300
	if v, err := strconv.Atoi(cfg["ttl_sec"]); err == nil && v > 0 {
		ttl = v
	}

	headers := map[string]string{}
	if cookie := cfg["cookie"]; cookie != "" {
		headers["Cookie"] = cookie
		mode = "proxy"
	}

	return &plugin.GetPlayURLResponse{
		URL:           target,
		ExpiresAtUnix: time.Now().UTC().Add(time.Duration(ttl) * time.Second).Unix(),
		Headers:       headers,
		Mode:          mode,
		Kind:          "original",
	}, nil
}

func main() {
	if os.Getenv("YIJIE_EXAMPLE_FAIL_FAST") == "1" {
		log.Fatal("simulated plugin startup failure")
	}
	if err := plugin.Serve(exampleManifest, &exampleAdapter{}); err != nil {
		log.Fatalf("example-plugin exited: %v", err)
	}
}
