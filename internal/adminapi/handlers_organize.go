package adminapi

import (
	"encoding/json"
	"net/http"

	"yijie/internal/organize"
)

func (s *Server) handleListWatchDirs(w http.ResponseWriter, r *http.Request) {
	list, err := s.org.ListWatchDirs(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateWatchDir(w http.ResponseWriter, r *http.Request) {
	var req organize.WatchDir
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	wd, err := s.org.CreateWatchDir(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, wd)
}

func (s *Server) handleUpdateWatchDir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name            string        `json:"name"`
		SourcePath      string        `json:"source_path"`
		TargetLibraryID string        `json:"target_library_id"`
		TargetRootPath  string        `json:"target_root_path"`
		Mode            organize.Mode `json:"mode"`
		NamingTemplate  string        `json:"naming_template"`
		MinSizeMB       int64         `json:"min_size_mb"`
		StableSeconds   int           `json:"stable_seconds"`
		AutoExecute     bool          `json:"auto_execute"`
		Enabled         *bool         `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	wd, err := s.org.UpdateWatchDir(r.Context(), r.PathValue("id"), organize.WatchDir{
		Name:            req.Name,
		SourcePath:      req.SourcePath,
		TargetLibraryID: req.TargetLibraryID,
		TargetRootPath:  req.TargetRootPath,
		Mode:            req.Mode,
		NamingTemplate:  req.NamingTemplate,
		MinSizeMB:       req.MinSizeMB,
		StableSeconds:   req.StableSeconds,
		AutoExecute:     req.AutoExecute,
		Enabled:         enabled,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, wd)
}

func (s *Server) handleDeleteWatchDir(w http.ResponseWriter, r *http.Request) {
	if err := s.org.DeleteWatchDir(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePreviewWatchDir(w http.ResponseWriter, r *http.Request) {
	items, err := s.org.PreviewWatchDir(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handlePollWatchDirs(w http.ResponseWriter, r *http.Request) {
	n, err := s.org.PollOnce(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"created": n})
}

func (s *Server) handleListOrganizeTasks(w http.ResponseWriter, r *http.Request) {
	list, err := s.org.ListTasks(r.Context(), r.URL.Query().Get("status"), 200)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleConfirmOrganizeTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title   string `json:"title"`
		Year    int    `json:"year"`
		Season  int    `json:"season"`
		Episode int    `json:"episode"`
		Type    string `json:"type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	t, err := s.org.ConfirmTask(r.Context(), r.PathValue("id"), req.Title, req.Year, req.Season, req.Episode, req.Type)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleExecutePendingOrganizeTasks(w http.ResponseWriter, r *http.Request) {
	pending, err := s.org.ListTasks(r.Context(), "pending", 200)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	executed, failed := 0, 0
	for _, t := range pending {
		if _, err := s.org.ExecuteTask(r.Context(), t.ID); err != nil {
			failed++
		} else {
			executed++
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"executed": executed, "failed": failed})
}

func (s *Server) handleExecuteOrganizeTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.org.ExecuteTask(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleRollbackOrganizeTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.org.RollbackTask(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// --- Strm & Plugins ---

