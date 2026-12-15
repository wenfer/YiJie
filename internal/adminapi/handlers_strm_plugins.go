package adminapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"yijie/internal/pluginmgr"
	"yijie/internal/sandbox"
	"yijie/internal/strm"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

func (s *Server) handleListStrmTasks(w http.ResponseWriter, r *http.Request) {
	list, err := s.strm.ListStrmTasks(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateStrmTask(w http.ResponseWriter, r *http.Request) {
	var req strm.StrmTask
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	t, err := s.strm.CreateStrmTask(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) handleUpdateStrmTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name            string `json:"name"`
		PluginID        string `json:"plugin_id"`
		RemotePath      string `json:"remote_path"`
		TargetLibraryID string `json:"target_library_id"`
		TargetDir       string `json:"target_dir"`
		CronExpr        string `json:"cron_expr"`
		Enabled         *bool  `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	t, err := s.strm.UpdateStrmTask(r.Context(), r.PathValue("id"), strm.StrmTask{
		Name:            req.Name,
		PluginID:        req.PluginID,
		RemotePath:      req.RemotePath,
		TargetLibraryID: req.TargetLibraryID,
		TargetDir:       req.TargetDir,
		CronExpr:        req.CronExpr,
		Enabled:         enabled,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleDeleteStrmTask(w http.ResponseWriter, r *http.Request) {
	if err := s.strm.DeleteStrmTask(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRunStrmTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	count, err := s.strm.RunStrmTask(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"generated": count})
}

func (s *Server) handleListStrmCache(w http.ResponseWriter, r *http.Request) {
	if s.delivery != nil {
		list := s.delivery.ListCacheEntries()
		if len(list) > 100 {
			list = list[:100]
		}
		writeJSON(w, http.StatusOK, list)
		return
	}
	if s.strm == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	list, err := s.strm.ListDirectLinkCache(r.Context(), 100)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleClearStrmCache(w http.ResponseWriter, r *http.Request) {
	if s.strm != nil {
		removed, err := s.strm.ClearDirectLinkCache(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]int64{"removed": removed})
		return
	}
	var removed int64
	if s.delivery != nil {
		removed = int64(s.delivery.ClearCache())
	}
	if s.db != nil {
		_, _ = s.db.ExecContext(r.Context(), `DELETE FROM direct_link_cache`)
	}
	writeJSON(w, http.StatusOK, map[string]int64{"removed": removed})
}

func (s *Server) handleListPlugins(w http.ResponseWriter, r *http.Request) {
	list, err := s.plugins.ListPlugins(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

const maxPluginUploadBytes int64 = 256 << 20

func pluginArchiveExt(filename string) string {
	lower := strings.ToLower(strings.TrimSpace(filename))
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		return ".tar.gz"
	case strings.HasSuffix(lower, ".tgz"):
		return ".tgz"
	case strings.HasSuffix(lower, ".zip"):
		return ".zip"
	default:
		return ""
	}
}

func saveUploadedPluginArchive(w http.ResponseWriter, r *http.Request) (string, string, func(), error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxPluginUploadBytes)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		return "", "", nil, fmt.Errorf("解析上传表单失败（单文件上限 256MB）: %w", err)
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		file, hdr, err = r.FormFile("archive")
		if err != nil {
			return "", "", nil, fmt.Errorf("请上传插件安装包文件（表单字段 file）")
		}
	}
	defer file.Close()

	ext := pluginArchiveExt(hdr.Filename)
	if ext == "" {
		return "", "", nil, fmt.Errorf("不支持的插件包格式 %q，仅支持 .tar.gz / .tgz / .zip", hdr.Filename)
	}

	tmp, err := os.CreateTemp("", "yijie-plugin-upload-*"+ext)
	if err != nil {
		return "", "", nil, fmt.Errorf("创建临时上传文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	written, copyErr := io.Copy(tmp, io.LimitReader(file, maxPluginUploadBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		cleanup()
		return "", "", nil, fmt.Errorf("写入插件安装包失败: %w", copyErr)
	}
	if closeErr != nil {
		cleanup()
		return "", "", nil, fmt.Errorf("关闭临时文件失败: %w", closeErr)
	}
	if written == 0 {
		cleanup()
		return "", "", nil, fmt.Errorf("上传的插件安装包为空")
	}
	if written > maxPluginUploadBytes {
		cleanup()
		return "", "", nil, fmt.Errorf("插件安装包超过 256MB 大小限制")
	}
	return tmpPath, filepath.Base(hdr.Filename), cleanup, nil
}

func (s *Server) handleInstallPlugin(w http.ResponseWriter, r *http.Request) {
	qAsync := strings.TrimSpace(r.URL.Query().Get("async"))
	isAsync := qAsync == "1" || strings.EqualFold(qAsync, "true")

	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		tmpPath, origName, cleanup, err := saveUploadedPluginArchive(w, r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if isAsync {
			st, err := s.plugins.StartInstallFromArchiveAsync(tmpPath, origName, "upload", cleanup)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusAccepted, st)
			return
		}
		defer cleanup()
		rec, err := s.plugins.InstallFromArchive(r.Context(), tmpPath)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, rec)
		return
	}

	var req struct {
		ArchivePath string            `json:"archive_path"`
		BinaryPath  string            `json:"binary_path"`
		Manifest    pluginv2.Manifest `json:"manifest"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if isAsync {
		if strings.TrimSpace(req.ArchivePath) == "" {
			writeErr(w, http.StatusBadRequest, "异步安装仅支持插件安装包路径")
			return
		}
		st, err := s.plugins.StartInstallFromArchiveAsync(req.ArchivePath, filepath.Base(req.ArchivePath), "path", nil)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, st)
		return
	}
	var (
		rec *pluginmgr.PluginRecord
		err error
	)
	if req.ArchivePath != "" {
		rec, err = s.plugins.InstallFromArchive(r.Context(), req.ArchivePath)
	} else {
		rec, err = s.plugins.InstallFromBinary(r.Context(), req.Manifest, req.BinaryPath)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleUpgradePlugin(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		tmpPath, _, cleanup, err := saveUploadedPluginArchive(w, r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		defer cleanup()
		if err := s.plugins.UpgradeFromArchive(r.Context(), id, tmpPath); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	var req struct {
		ArchivePath string            `json:"archive_path"`
		BinaryPath  string            `json:"binary_path"`
		Manifest    pluginv2.Manifest `json:"manifest"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	var err error
	if req.ArchivePath != "" {
		err = s.plugins.UpgradeFromArchive(r.Context(), id, req.ArchivePath)
	} else {
		err = s.plugins.Upgrade(r.Context(), id, req.Manifest, req.BinaryPath)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePluginSandbox(w http.ResponseWriter, _ *http.Request) {
	maxMemMB := 0
	if s.cfg != nil {
		maxMemMB = s.cfg.Get().PluginMaxMemoryMB
	}
	writeJSON(w, http.StatusOK, struct {
		sandbox.HostReport
		PluginMaxMemoryMB int `json:"plugin_max_memory_mb"`
	}{
		HostReport:        s.plugins.SandboxReport(),
		PluginMaxMemoryMB: maxMemMB,
	})
}

func (s *Server) handleListPluginMarketplace(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "插件服务未启用")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("refresh"))
	refresh := q == "1" || strings.EqualFold(q, "true")
	resp, err := s.plugins.ListMarketplace(r.Context(), refresh)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUpdatePluginMarketplaceSource(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "插件服务未启用")
		return
	}
	var req struct {
		RegistryURL  string `json:"registry_url"`
		MirrorPrefix string `json:"mirror_prefix"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.plugins.UpdateMarketplaceSource(req.RegistryURL, req.MirrorPrefix); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.plugins.GetMarketplaceSource())
}

func (s *Server) handleInstallMarketplacePlugin(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "插件服务未启用")
		return
	}
	id := r.PathValue("id")
	qAsync := strings.TrimSpace(r.URL.Query().Get("async"))
	if qAsync == "1" || strings.EqualFold(qAsync, "true") {
		st, err := s.plugins.StartInstallFromMarketplaceAsync(id)
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, st)
		return
	}
	rec, err := s.plugins.InstallFromMarketplace(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleGetMarketplaceInstallStatus(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "插件服务未启用")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if st, ok := s.plugins.GetMarketplaceInstallState(id); ok {
		writeJSON(w, http.StatusOK, st)
		return
	}
	writeJSON(w, http.StatusOK, pluginmgr.MarketplaceInstallState{
		PluginID: id,
		Status:   "unknown",
	})
}

func (s *Server) handleGetPluginInstallTask(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "插件服务未启用")
		return
	}
	taskID := strings.TrimSpace(r.PathValue("taskId"))
	st, ok := s.plugins.GetInstallTask(taskID)
	if !ok {
		writeErr(w, http.StatusNotFound, "安装任务不存在")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleStreamPluginInstallTask(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "插件服务未启用")
		return
	}
	taskID := strings.TrimSpace(r.PathValue("taskId"))
	snap, ch, cancel, ok := s.plugins.SubscribeInstallTask(taskID)
	if !ok {
		writeErr(w, http.StatusNotFound, "安装任务不存在")
		return
	}
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	fl, _ := w.(http.Flusher)
	sendSnapshot := func(st pluginmgr.MarketplaceInstallState) bool {
		raw, err := json.Marshal(st)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: progress\ndata: %s\n\n", raw); err != nil {
			return false
		}
		if fl != nil {
			fl.Flush()
		}
		return true
	}

	if !sendSnapshot(snap) {
		return
	}
	if snap.Status == "succeeded" || snap.Status == "failed" {
		return
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		case next, open := <-ch:
			if !open {
				return
			}
			if !sendSnapshot(next) {
				return
			}
			if next.Status == "succeeded" || next.Status == "failed" {
				return
			}
		}
	}
}

func (s *Server) handleEnablePlugin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RiskConfirmed     bool `json:"risk_confirmed"`
		DegradedConfirmed bool `json:"degraded_confirmed"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	id := r.PathValue("id")
	qAsync := strings.TrimSpace(r.URL.Query().Get("async"))
	if qAsync == "1" || strings.EqualFold(qAsync, "true") {
		st, err := s.plugins.StartEnableAsync(id, req.RiskConfirmed, req.DegradedConfirmed)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, st)
		return
	}
	if err := s.plugins.Enable(r.Context(), id, req.RiskConfirmed, req.DegradedConfirmed); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDisablePlugin(w http.ResponseWriter, r *http.Request) {
	if err := s.plugins.Disable(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleUninstallPlugin(w http.ResponseWriter, r *http.Request) {
	purge := r.URL.Query().Get("purge") == "true"
	if err := s.plugins.Uninstall(r.Context(), r.PathValue("id"), purge); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetPluginConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.plugins.GetMaskedConfig(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleSetPluginConfig(w http.ResponseWriter, r *http.Request) {
	var cfgMap map[string]string
	if err := json.NewDecoder(r.Body).Decode(&cfgMap); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.plugins.SetConfig(r.Context(), r.PathValue("id"), cfgMap); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func cleanVirtualDirPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "/"
	}
	parts := strings.Split(trimmed, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return "/"
	}
	return "/" + strings.Join(out, "/")
}

func parentVirtualDirPath(clean string) string {
	if clean == "/" {
		return ""
	}
	idx := strings.LastIndexByte(clean, '/')
	if idx <= 0 {
		return "/"
	}
	return clean[:idx]
}

func (s *Server) handleBrowsePluginDirs(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "插件服务未启用")
		return
	}
	id := r.PathValue("id")
	target := cleanVirtualDirPath(r.URL.Query().Get("path"))
	resp, err := s.plugins.ListDir(r.Context(), id, pluginv2.ListDirRequest{
		Path:     target,
		PageSize: 500,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	type dirItem struct {
		Name      string `json:"name"`
		Path      string `json:"path"`
		RemoteRef string `json:"remote_ref,omitempty"`
		FileID    string `json:"file_id,omitempty"`
	}
	entries := make([]dirItem, 0)
	for _, e := range resp.Entries {
		if !e.IsDir || strings.TrimSpace(e.Name) == "" {
			continue
		}
		childPath := "/" + strings.TrimPrefix(e.Name, "/")
		if target != "/" {
			childPath = target + "/" + strings.TrimPrefix(e.Name, "/")
		}
		entries = append(entries, dirItem{
			Name:      e.Name,
			Path:      cleanVirtualDirPath(childPath),
			RemoteRef: e.RemoteRef,
			FileID:    e.RemoteRef,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"path":    target,
		"parent":  parentVirtualDirPath(target),
		"entries": entries,
	})
}

func (s *Server) handleStartPluginQRAuth(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "插件服务未启用")
		return
	}
	id := r.PathValue("id")
	var req struct {
		App string `json:"app"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	resp, err := s.plugins.StartQRAuth(r.Context(), id, req.App)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePollPluginQRAuth(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "插件服务未启用")
		return
	}
	id := r.PathValue("id")
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if sessionID == "" {
		writeErr(w, http.StatusBadRequest, "缺少 session_id")
		return
	}
	resp, err := s.plugins.PollQRAuth(r.Context(), id, sessionID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetPluginLogs(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "插件服务未启用")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": s.plugins.GetLogs(r.PathValue("id"))})
}

func (s *Server) handlePluginStats(w http.ResponseWriter, r *http.Request) {
	if s.events == nil {
		writeJSON(w, http.StatusOK, telemetry.PluginStatsSummary{})
		return
	}
	summary, err := s.events.GetPluginStats(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// --- Users & Devices ---

