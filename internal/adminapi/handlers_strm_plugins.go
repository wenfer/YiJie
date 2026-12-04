package adminapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"

	"yijie/internal/pluginmgr"
	"yijie/internal/strm"
	"yijie/internal/telemetry"
	"yijie/sdk/plugin"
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
	list, err := s.strm.ListDirectLinkCache(r.Context(), 100)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleClearStrmCache(w http.ResponseWriter, r *http.Request) {
	removed, err := s.strm.ClearDirectLinkCache(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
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

func saveUploadedPluginArchive(w http.ResponseWriter, r *http.Request) (string, func(), error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxPluginUploadBytes)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		return "", nil, fmt.Errorf("解析上传表单失败（单文件上限 256MB）: %w", err)
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		file, hdr, err = r.FormFile("archive")
		if err != nil {
			return "", nil, fmt.Errorf("请上传插件安装包文件（表单字段 file）")
		}
	}
	defer file.Close()

	ext := pluginArchiveExt(hdr.Filename)
	if ext == "" {
		return "", nil, fmt.Errorf("不支持的插件包格式 %q，仅支持 .tar.gz / .tgz / .zip", hdr.Filename)
	}

	tmp, err := os.CreateTemp("", "yijie-plugin-upload-*"+ext)
	if err != nil {
		return "", nil, fmt.Errorf("创建临时上传文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	written, copyErr := io.Copy(tmp, io.LimitReader(file, maxPluginUploadBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		cleanup()
		return "", nil, fmt.Errorf("写入插件安装包失败: %w", copyErr)
	}
	if closeErr != nil {
		cleanup()
		return "", nil, fmt.Errorf("关闭临时文件失败: %w", closeErr)
	}
	if written == 0 {
		cleanup()
		return "", nil, fmt.Errorf("上传的插件安装包为空")
	}
	if written > maxPluginUploadBytes {
		cleanup()
		return "", nil, fmt.Errorf("插件安装包超过 256MB 大小限制")
	}
	return tmpPath, cleanup, nil
}

func (s *Server) handleInstallPlugin(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		tmpPath, cleanup, err := saveUploadedPluginArchive(w, r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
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
		ArchivePath string          `json:"archive_path"`
		BinaryPath  string          `json:"binary_path"`
		Manifest    plugin.Manifest `json:"manifest"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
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
		tmpPath, cleanup, err := saveUploadedPluginArchive(w, r)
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
		ArchivePath string          `json:"archive_path"`
		BinaryPath  string          `json:"binary_path"`
		Manifest    plugin.Manifest `json:"manifest"`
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
	writeJSON(w, http.StatusOK, s.plugins.SandboxReport())
}

func (s *Server) handleEnablePlugin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RiskConfirmed     bool `json:"risk_confirmed"`
		DegradedConfirmed bool `json:"degraded_confirmed"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if err := s.plugins.Enable(r.Context(), r.PathValue("id"), req.RiskConfirmed, req.DegradedConfirmed); err != nil {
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
	id := r.PathValue("id")
	cli, err := s.plugins.GetClient(id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "插件未运行，请先启用插件并确保配置有效")
		return
	}
	target := cleanVirtualDirPath(r.URL.Query().Get("path"))
	resp, err := cli.ListDir(r.Context(), plugin.ListDirRequest{
		Path:     target,
		PageSize: 500,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	type dirItem struct {
		Name   string `json:"name"`
		Path   string `json:"path"`
		FileID string `json:"file_id,omitempty"`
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
			Name:   e.Name,
			Path:   cleanVirtualDirPath(childPath),
			FileID: e.FileID,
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

func (s *Server) handlePluginL2Search(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Keyword   string `json:"keyword"`
		MediaType string `json:"media_type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	resp, err := s.plugins.L2Search(r.Context(), r.PathValue("id"), req.Keyword, req.MediaType)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePluginL2AddOffline(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Resource  string `json:"resource"`
		TargetDir string `json:"target_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	resp, err := s.plugins.L2AddOffline(r.Context(), r.PathValue("id"), req.Resource, req.TargetDir)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePluginL2Download(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Resource  string `json:"resource"`
		TargetDir string `json:"target_dir"`
		Filename  string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	resp, err := s.plugins.L2Download(r.Context(), r.PathValue("id"), req.Resource, req.TargetDir, req.Filename)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePluginL2TaskStatus(w http.ResponseWriter, r *http.Request) {
	resp, err := s.plugins.L2TaskStatus(r.Context(), r.PathValue("id"), r.PathValue("taskId"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// --- Users & Devices ---

