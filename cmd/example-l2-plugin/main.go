//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/sdk/plugin"
)

var l2Manifest = plugin.Manifest{
	ID:              "example-l2-storage",
	Name:            "YiJie L2 扩展网盘示例插件",
	Version:         "0.3.0",
	ContractVersion: "1.2",
	Entrypoint:      "example-l2-plugin",
	Description:     "独立示例 L1+L2 插件（v1.2 沙箱感知）：提供 ListDir/GetPlayURL 及 L2 Search/AddOffline/Download/TaskStatus。",
	Sandbox: &plugin.SandboxMeta{
		RequireOutboundProxy: true,
	},
	Capabilities: []string{
		"L1.ListDir",
		"L1.GetPlayURL",
		"L2.Search",
		"L2.AddOffline",
		"L2.Download",
		"L2.TaskStatus",
	},
	ConfigSchema: []plugin.ConfigField{
		{Key: "base_url", Label: "测试媒体服务地址", Type: "string", Required: true, Default: "http://127.0.0.1:18080"},
		{Key: "api_token", Label: "示例 API 令牌", Type: "secret", Required: false, Description: "用于验证 L2 调用鉴权与导出脱敏"},
		{Key: "allow_write_dir", Label: "下载允许目录", Type: "string", Required: false, Default: "/tmp"},
	},
	Permissions: plugin.Permissions{
		NetworkDomains: []string{"127.0.0.1", "localhost", "*.example.com"},
		ReadDirs:       []string{"/tmp", "/media"},
		WriteDirs:      []string{"/tmp", "/media"},
	},
}

type taskRecord struct {
	id       string
	resource string
	target   string
	state    string
	pct      float64
	msg      string
	polls    int
}

type l2Adapter struct {
	mu    sync.RWMutex
	cfg   map[string]string
	tasks map[string]*taskRecord
	seq   int
}

func newL2Adapter() *l2Adapter {
	return &l2Adapter{
		cfg:   make(map[string]string),
		tasks: make(map[string]*taskRecord),
	}
}

func (a *l2Adapter) Configure(_ context.Context, cfg map[string]string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg = make(map[string]string, len(cfg))
	for k, v := range cfg {
		a.cfg[k] = v
	}
	return nil
}

func (a *l2Adapter) Health(_ context.Context) (bool, string) {
	return true, "l2-ok"
}

func (a *l2Adapter) ListDir(_ context.Context, req plugin.ListDirRequest) (*plugin.ListDirResponse, error) {
	items := []plugin.DirEntry{
		{FileID: "l2/Dune.2021.mp4", Name: "Dune.2021.mp4", IsDir: false, SizeBytes: 1024 * 1024 * 1800, ModifiedUnix: 1700001000},
		{FileID: "l2/Oppenheimer.2023.mkv", Name: "Oppenheimer.2023.mkv", IsDir: false, SizeBytes: 1024 * 1024 * 2200, ModifiedUnix: 1700002000},
	}
	prefix := strings.TrimPrefix(req.Path, "/")
	var filtered []plugin.DirEntry
	for _, it := range items {
		if prefix == "" || strings.HasPrefix(it.FileID, prefix) {
			filtered = append(filtered, it)
		}
	}
	return &plugin.ListDirResponse{Entries: filtered, HasMore: false}, nil
}

func (a *l2Adapter) GetPlayURL(_ context.Context, req plugin.GetPlayURLRequest) (*plugin.GetPlayURLResponse, error) {
	a.mu.RLock()
	baseURL := strings.TrimRight(a.cfg["base_url"], "/")
	a.mu.RUnlock()
	if baseURL == "" {
		baseURL = "http://127.0.0.1:18080"
	}
	target := fmt.Sprintf("%s/%s", baseURL, strings.TrimLeft(path.Clean("/"+req.FileID), "/"))
	if err := plugin.CheckNetworkPermission(l2Manifest.Permissions, target); err != nil {
		return nil, err
	}
	return &plugin.GetPlayURLResponse{
		URL:           target,
		ExpiresAtUnix: time.Now().UTC().Add(5 * time.Minute).Unix(),
		Mode:          "redirect",
		Kind:          "original",
	}, nil
}

func (a *l2Adapter) checkAuthAndCancel(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.RLock()
	tok := a.cfg["api_token"]
	a.mu.RUnlock()
	if strings.EqualFold(strings.TrimSpace(tok), "invalid") {
		return errors.New("unauthorized: plugin api_token rejected")
	}
	return nil
}

func (a *l2Adapter) Search(ctx context.Context, req plugin.SearchRequest) (*plugin.SearchResponse, error) {
	if err := a.checkAuthAndCancel(ctx); err != nil {
		return nil, err
	}
	kw := strings.TrimSpace(req.Keyword)
	if kw == "" {
		return nil, errors.New("search keyword required")
	}
	if strings.EqualFold(kw, "slow-cancel") {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	catalog := []plugin.SearchResultItem{
		{ResourceID: "res-dune-2021", Title: "Dune (2021) 4K HDR [L2 示例资源]", SizeBytes: 4294967296, Extra: `{"media_type":"movie","source":"l2-example"}`},
		{ResourceID: "res-interstellar-2014", Title: "Interstellar (2014) Remux [L2 示例资源]", SizeBytes: 8589934592, Extra: `{"media_type":"movie","source":"l2-example"}`},
		{ResourceID: "res-andor-s01", Title: "Andor S01 Complete [L2 示例资源]", SizeBytes: 6442450944, Extra: `{"media_type":"tv","source":"l2-example"}`},
	}
	qLower := strings.ToLower(kw)
	out := make([]plugin.SearchResultItem, 0)
	for _, it := range catalog {
		if strings.Contains(strings.ToLower(it.Title), qLower) || strings.Contains(strings.ToLower(it.ResourceID), qLower) {
			out = append(out, it)
		}
	}
	return &plugin.SearchResponse{Items: out}, nil
}

func (a *l2Adapter) AddOffline(ctx context.Context, req plugin.AddOfflineRequest) (*plugin.AddOfflineResponse, error) {
	taskID, err := a.enqueueTask(ctx, "offline", req.Resource, req.TargetDir)
	if err != nil {
		return nil, err
	}
	return &plugin.AddOfflineResponse{TaskID: taskID}, nil
}

func (a *l2Adapter) Download(ctx context.Context, req plugin.DownloadRequest) (*plugin.DownloadResponse, error) {
	target := req.TargetDir
	if target != "" && req.Filename != "" {
		target = filepath.Join(target, filepath.Base(req.Filename))
	}
	taskID, err := a.enqueueTask(ctx, "download", req.Resource, target)
	if err != nil {
		return nil, err
	}
	return &plugin.DownloadResponse{TaskID: taskID}, nil
}

func (a *l2Adapter) enqueueTask(ctx context.Context, kind, resource, target string) (string, error) {
	if err := a.checkAuthAndCancel(ctx); err != nil {
		return "", err
	}
	res := strings.TrimSpace(resource)
	if res == "" {
		return "", errors.New("resource required")
	}
	if strings.HasPrefix(res, "error://") {
		return "", fmt.Errorf("%s failed: simulated upstream rejection", kind)
	}
	if strings.HasPrefix(res, "http://") || strings.HasPrefix(res, "https://") {
		if err := plugin.CheckNetworkPermission(l2Manifest.Permissions, res); err != nil {
			return "", err
		}
	}
	if target != "" {
		if err := plugin.CheckPathPermission(l2Manifest.Permissions, target, true); err != nil {
			return "", err
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.seq++
	id := fmt.Sprintf("%s-%s", kind, strconv.Itoa(a.seq))
	a.tasks[id] = &taskRecord{
		id:       id,
		resource: res,
		target:   target,
		state:    "running",
		pct:      25.0,
		msg:      fmt.Sprintf("%s task accepted", kind),
	}
	return id, nil
}

func (a *l2Adapter) TaskStatus(ctx context.Context, req plugin.TaskStatusRequest) (*plugin.TaskStatusResponse, error) {
	if err := a.checkAuthAndCancel(ctx); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.tasks[req.TaskID]
	if !ok {
		return nil, fmt.Errorf("task %q not found", req.TaskID)
	}
	rec.polls++
	if rec.polls >= 2 {
		rec.state = "completed"
		rec.pct = 100.0
		rec.msg = "completed"
	} else {
		rec.state = "running"
		rec.pct = 60.0
		rec.msg = "in_progress"
	}
	return &plugin.TaskStatusResponse{
		TaskID:      rec.id,
		State:       rec.state,
		ProgressPct: rec.pct,
		Message:     rec.msg,
	}, nil
}

func main() {
	if err := plugin.Serve(l2Manifest, newL2Adapter()); err != nil {
		log.Fatalf("example-l2-plugin exited: %v", err)
	}
}
