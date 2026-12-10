package adminapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"yijie/internal/auth"
	"yijie/internal/bot"
)

func (s *Server) handleListIMBots(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []bot.BotView{}})
		return
	}
	items, err := s.bots.ListBots(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []bot.BotView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateIMBot(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		writeErr(w, http.StatusServiceUnavailable, "机器人服务未初始化")
		return
	}
	var req bot.CreateBotInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	created, err := s.bots.CreateBot(r.Context(), req)
	if err != nil {
		if errors.Is(err, bot.ErrInvalidInput) || errors.Is(err, bot.ErrSSRFBlocked) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"bot": created})
}

func (s *Server) handleUpdateIMBot(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		writeErr(w, http.StatusServiceUnavailable, "机器人服务未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req bot.UpdateBotInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	updated, err := s.bots.UpdateBot(r.Context(), id, req)
	if err != nil {
		if errors.Is(err, bot.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "机器人不存在")
			return
		}
		if errors.Is(err, bot.ErrInvalidInput) || errors.Is(err, bot.ErrSSRFBlocked) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bot": updated})
}

func (s *Server) handleDeleteIMBot(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		writeErr(w, http.StatusServiceUnavailable, "机器人服务未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.bots.DeleteBot(r.Context(), id); err != nil {
		if errors.Is(err, bot.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "机器人不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTestIMBot(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		writeErr(w, http.StatusServiceUnavailable, "机器人服务未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.bots.TestBot(r.Context(), id); err != nil {
		if errors.Is(err, bot.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "机器人不存在")
			return
		}
		if errors.Is(err, bot.ErrSSRFBlocked) || errors.Is(err, bot.ErrInvalidInput) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "机器人连接正常"})
}

func (s *Server) handleListIMBindings(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []bot.BindingView{}})
		return
	}
	items, err := s.bots.ListAllBindings(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []bot.BindingView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleDeleteIMBinding(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		writeErr(w, http.StatusServiceUnavailable, "机器人服务未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.bots.DeleteBinding(r.Context(), id); err != nil {
		if errors.Is(err, bot.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "绑定记录不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCreateIMBindCode(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		writeErr(w, http.StatusServiceUnavailable, "机器人服务未初始化")
		return
	}
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	var req struct {
		UserID string `json:"user_id"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "请求体格式无效")
			return
		}
	}
	targetUserID := strings.TrimSpace(req.UserID)
	if targetUserID == "" || targetUserID == sess.User.ID {
		targetUserID = sess.User.ID
	} else {
		if !sess.User.IsAdmin() && !sess.User.HasPermission(auth.PermAdminSettings) {
			writeErr(w, http.StatusForbidden, "无权为其他用户生成绑定码")
			return
		}
		if _, err := s.auth.GetUser(r.Context(), targetUserID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeErr(w, http.StatusNotFound, "用户不存在")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	bc, err := s.bots.CreateBindCode(targetUserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, bc)
}

func (s *Server) handleListMyIMBindings(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []bot.BindingView{}})
		return
	}
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	items, err := s.bots.ListBindingsByUser(r.Context(), sess.User.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []bot.BindingView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleDeleteMyIMBinding(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		writeErr(w, http.StatusServiceUnavailable, "机器人服务未初始化")
		return
	}
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.bots.DeleteUserBinding(r.Context(), sess.User.ID, id); err != nil {
		if errors.Is(err, bot.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "绑定记录不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleIMWebhook(w http.ResponseWriter, r *http.Request) {
	if s.bots == nil {
		http.Error(w, "bot service unavailable", http.StatusServiceUnavailable)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "missing bot id", http.StatusBadRequest)
		return
	}
	s.bots.HandleWebhook(w, r, id)
}
