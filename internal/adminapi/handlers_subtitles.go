package adminapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (s *Server) handleSearchItemSubtitles(w http.ResponseWriter, r *http.Request) {
	if s.scr == nil {
		writeErr(w, http.StatusNotImplemented, "字幕检索服务未挂载")
		return
	}
	id := r.PathValue("id")
	var title, origTitle string
	if err := s.db.QueryRowContext(r.Context(), `SELECT title, original_title FROM media_items WHERE id = ?`, id).Scan(&title, &origTitle); err != nil {
		writeErr(w, http.StatusNotFound, "条目不存在")
		return
	}

	reqSourceID := strings.TrimSpace(r.URL.Query().Get("source_id"))
	var sourcePath, sourceKind string
	if reqSourceID != "" {
		_ = s.db.QueryRowContext(r.Context(), `SELECT file_path, kind FROM media_sources WHERE id = ? AND item_id = ?`, reqSourceID, id).Scan(&sourcePath, &sourceKind)
	} else {
		_ = s.db.QueryRowContext(r.Context(), `SELECT file_path, kind FROM media_sources WHERE item_id = ? ORDER BY created_at ASC LIMIT 1`, id).Scan(&sourcePath, &sourceKind)
	}

	localPath := ""
	if sourceKind == "local" {
		localPath = sourcePath
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		if sourcePath != "" && sourceKind == "local" {
			base := filepath.Base(sourcePath)
			q = strings.TrimSuffix(base, filepath.Ext(base))
		} else if title != "" {
			q = title
		} else {
			q = origTitle
		}
	}

	provider := strings.TrimSpace(r.URL.Query().Get("provider"))
	lang := strings.TrimSpace(r.URL.Query().Get("lang"))

	res, err := s.scr.SearchSubtitles(r.Context(), q, localPath, provider, lang)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDownloadItemSubtitle(w http.ResponseWriter, r *http.Request) {
	if s.scr == nil || s.lib == nil {
		writeErr(w, http.StatusNotImplemented, "字幕服务未启用")
		return
	}
	id := r.PathValue("id")
	var req struct {
		URL      string `json:"url"`
		Ext      string `json:"ext"`
		Language string `json:"language"`
		SourceID string `json:"source_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "无效的请求体")
		return
	}
	if strings.TrimSpace(req.URL) == "" {
		writeErr(w, http.StatusBadRequest, "缺少字幕下载地址")
		return
	}

	var srcID, filePath string
	var err error
	if strings.TrimSpace(req.SourceID) != "" {
		err = s.db.QueryRowContext(r.Context(), `SELECT id, file_path FROM media_sources WHERE id = ? AND item_id = ?`, req.SourceID, id).Scan(&srcID, &filePath)
	} else {
		err = s.db.QueryRowContext(r.Context(), `SELECT id, file_path FROM media_sources WHERE item_id = ? ORDER BY CASE WHEN kind = 'local' THEN 0 ELSE 1 END, created_at ASC LIMIT 1`, id).Scan(&srcID, &filePath)
	}
	if err != nil || strings.TrimSpace(filePath) == "" {
		writeErr(w, http.StatusBadRequest, "当前媒体暂无可用媒体源路径，无法保存外挂字幕")
		return
	}

	savedPath, err := s.scr.DownloadSubtitleToMedia(r.Context(), filePath, req.URL, req.Ext, req.Language)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	s.lib.SyncSourceSubtitles(r.Context(), id, srcID, filePath)
	if s.onLibraryChanged != nil {
		var libID string
		if s.db.QueryRowContext(r.Context(), `SELECT library_id FROM media_items WHERE id = ?`, id).Scan(&libID) == nil && libID != "" {
			s.onLibraryChanged(libID, []string{id})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"file_path": savedPath,
		"file_name": filepath.Base(savedPath),
		"language":  req.Language,
		"ext":       strings.TrimPrefix(strings.ToLower(filepath.Ext(savedPath)), "."),
	})
}

func (s *Server) handleDeleteItemSubtitle(w http.ResponseWriter, r *http.Request) {
	if s.lib == nil {
		writeErr(w, http.StatusNotImplemented, "媒体库服务未启用")
		return
	}
	id := r.PathValue("id")
	subID := r.PathValue("subId")

	var srcID, subPath string
	err := s.db.QueryRowContext(r.Context(), `SELECT source_id, file_path FROM external_subtitles WHERE id = ? AND item_id = ?`, subID, id).Scan(&srcID, &subPath)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "字幕记录不存在")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var srcPath string
	_ = s.db.QueryRowContext(r.Context(), `SELECT file_path FROM media_sources WHERE id = ?`, srcID).Scan(&srcPath)

	ext := strings.ToLower(filepath.Ext(subPath))
	if srcPath != "" && (ext == ".srt" || ext == ".ass" || ext == ".ssa" || ext == ".vtt") {
		srcDir := filepath.Clean(filepath.Dir(srcPath))
		subDir := filepath.Clean(filepath.Dir(subPath))
		if subDir == srcDir {
			if rmErr := os.Remove(subPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				writeErr(w, http.StatusInternalServerError, "删除字幕文件失败: "+rmErr.Error())
				return
			}
		}
		s.lib.SyncSourceSubtitles(r.Context(), id, srcID, srcPath)
	} else {
		_, _ = s.db.ExecContext(r.Context(), `DELETE FROM external_subtitles WHERE id = ? AND item_id = ?`, subID, id)
	}

	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
