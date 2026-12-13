package pluginmgr

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"yijie/internal/telemetry"
)

const (
	maxInstallTaskLogs      = 200
	maxRetainedInstallTasks = 30
)

// InstallLogEntry represents a single timestamped log line emitted during plugin installation or upgrade.
type InstallLogEntry struct {
	Seq       int    `json:"seq"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"` // info | warn | error | success
	Message   string `json:"message"`
}

// PluginTaskState represents the progress, stage, transfer metrics, and logs of a plugin install/upgrade/enable task.
// JSON fields plugin_id, status, error, and updated_at remain backward-compatible with legacy status polling.
type PluginTaskState struct {
	TaskID           string            `json:"task_id,omitempty"`
	PluginID         string            `json:"plugin_id"`
	PluginName       string            `json:"plugin_name,omitempty"`
	Version          string            `json:"version,omitempty"`
	Source           string            `json:"source,omitempty"` // marketplace | upload | path | enable
	Action           string            `json:"action,omitempty"` // install | upgrade | enable
	Status           string            `json:"status"`           // pending | running | succeeded | failed | unknown
	Stage            string            `json:"stage,omitempty"`
	StageLabel       string            `json:"stage_label,omitempty"`
	Progress         int               `json:"progress"`
	DownloadedBytes  int64             `json:"downloaded_bytes,omitempty"`
	TotalBytes       int64             `json:"total_bytes,omitempty"`
	SpeedBytesPerSec int64             `json:"speed_bytes_per_sec,omitempty"`
	Logs             []InstallLogEntry `json:"logs,omitempty"`
	Error            string            `json:"error,omitempty"`
	StartedAt        string            `json:"started_at,omitempty"`
	FinishedAt       string            `json:"finished_at,omitempty"`
	UpdatedAt        string            `json:"updated_at"`
}

// MarketplaceInstallState is kept as a backward-compatible alias for PluginTaskState.
type MarketplaceInstallState = PluginTaskState

type installTask struct {
	mu      sync.Mutex // leaf lock; never call Manager methods or do I/O while holding it
	now     func() time.Time
	state   MarketplaceInstallState
	nextSub uint64
	subs    map[uint64]chan MarketplaceInstallState
}

func newInstallTask(nowFn func() time.Time, taskID, pluginID, pluginName, source, action string) *installTask {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	ts := nowFn().UTC().Format(time.RFC3339Nano)
	initLabel := "准备安装"
	switch action {
	case "enable":
		initLabel = "准备启用"
	case "upgrade":
		initLabel = "准备升级"
	}
	return &installTask{
		now: nowFn,
		state: MarketplaceInstallState{
			TaskID:     taskID,
			PluginID:   pluginID,
			PluginName: pluginName,
			Source:     source,
			Action:     action,
			Status:     "running",
			Stage:      "preparing",
			StageLabel: initLabel,
			Progress:   0,
			Logs:       make([]InstallLogEntry, 0, 16),
			StartedAt:  ts,
			UpdatedAt:  ts,
		},
		subs: make(map[uint64]chan MarketplaceInstallState),
	}
}

func cloneInstallState(st MarketplaceInstallState) MarketplaceInstallState {
	if len(st.Logs) > 0 {
		logsCopy := make([]InstallLogEntry, len(st.Logs))
		copy(logsCopy, st.Logs)
		st.Logs = logsCopy
	} else {
		st.Logs = nil
	}
	return st
}

func (t *installTask) snapshot() MarketplaceInstallState {
	if t == nil {
		return MarketplaceInstallState{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return cloneInstallState(t.state)
}

func (t *installTask) subscribe() (MarketplaceInstallState, <-chan MarketplaceInstallState, func()) {
	if t == nil {
		ch := make(chan MarketplaceInstallState)
		close(ch)
		return MarketplaceInstallState{}, ch, func() {}
	}
	t.mu.Lock()
	snap := cloneInstallState(t.state)
	if t.state.Status == "succeeded" || t.state.Status == "failed" {
		t.mu.Unlock()
		ch := make(chan MarketplaceInstallState)
		close(ch)
		return snap, ch, func() {}
	}
	t.nextSub++
	subID := t.nextSub
	ch := make(chan MarketplaceInstallState, 16)
	t.subs[subID] = ch
	t.mu.Unlock()

	cancel := func() {
		t.mu.Lock()
		if existing, ok := t.subs[subID]; ok {
			delete(t.subs, subID)
			close(existing)
		}
		t.mu.Unlock()
	}
	return snap, ch, cancel
}

func (t *installTask) broadcastLocked() {
	if len(t.subs) == 0 {
		return
	}
	snap := cloneInstallState(t.state)
	for _, ch := range t.subs {
		select {
		case ch <- snap:
		default:
			// Drop one stale frame so slow readers never block installation, then push latest snapshot.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- snap:
			default:
			}
		}
	}
}

func (t *installTask) closeSubsLocked() {
	for id, ch := range t.subs {
		delete(t.subs, id)
		close(ch)
	}
}

func (t *installTask) setMeta(pluginID, pluginName, version, action string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.TrimSpace(pluginID) != "" {
		t.state.PluginID = strings.TrimSpace(pluginID)
	}
	if strings.TrimSpace(pluginName) != "" {
		t.state.PluginName = strings.TrimSpace(pluginName)
	}
	if strings.TrimSpace(version) != "" {
		t.state.Version = strings.TrimSpace(version)
	}
	if strings.TrimSpace(action) != "" {
		t.state.Action = strings.TrimSpace(action)
	}
	t.state.UpdatedAt = t.now().UTC().Format(time.RFC3339Nano)
	t.broadcastLocked()
}

func (t *installTask) setStage(stage, label string, progress int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.state.Stage = stage
	t.state.StageLabel = label
	if progress >= 0 {
		if progress > 100 {
			progress = 100
		}
		if progress > t.state.Progress || stage == "failed" {
			t.state.Progress = progress
		}
	}
	t.state.UpdatedAt = t.now().UTC().Format(time.RFC3339Nano)
	t.broadcastLocked()
}

func (t *installTask) updateTransfer(downloaded, total, speed int64, progress int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.state.DownloadedBytes = downloaded
	if total > 0 {
		t.state.TotalBytes = total
	}
	t.state.SpeedBytesPerSec = speed
	if progress >= 0 {
		if progress > 100 {
			progress = 100
		}
		if progress > t.state.Progress {
			t.state.Progress = progress
		}
	}
	t.state.UpdatedAt = t.now().UTC().Format(time.RFC3339Nano)
	t.broadcastLocked()
}

func (t *installTask) resetTransferForRetry(stageLabel string, progress int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.state.Stage = "downloading"
	t.state.StageLabel = stageLabel
	t.state.DownloadedBytes = 0
	t.state.SpeedBytesPerSec = 0
	if progress < 0 {
		progress = 0
	} else if progress > 100 {
		progress = 100
	}
	t.state.Progress = progress
	t.state.UpdatedAt = t.now().UTC().Format(time.RFC3339Nano)
	t.broadcastLocked()
}

func sanitizeInstallText(msg string) string {
	return telemetry.RedactURLsInText(telemetry.RedactSensitive(strings.TrimSpace(msg)))
}

func (t *installTask) appendLogLocked(level, msg string) {
	clean := sanitizeInstallText(msg)
	if clean == "" {
		return
	}
	if level == "" {
		level = "info"
	}
	seq := 1
	if n := len(t.state.Logs); n > 0 {
		seq = t.state.Logs[n-1].Seq + 1
	}
	entry := InstallLogEntry{
		Seq:       seq,
		Timestamp: t.now().UTC().Format(time.RFC3339Nano),
		Level:     level,
		Message:   clean,
	}
	t.state.Logs = append(t.state.Logs, entry)
	if len(t.state.Logs) > maxInstallTaskLogs {
		drop := len(t.state.Logs) - maxInstallTaskLogs
		copy(t.state.Logs, t.state.Logs[drop:])
		t.state.Logs = t.state.Logs[:maxInstallTaskLogs]
	}
}

func (t *installTask) log(level, format string, args ...any) {
	if t == nil {
		return
	}
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.appendLogLocked(level, msg)
	t.state.UpdatedAt = t.now().UTC().Format(time.RFC3339Nano)
	t.broadcastLocked()
}

func (t *installTask) complete(rec *PluginRecord) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if rec != nil {
		if rec.ID != "" {
			t.state.PluginID = rec.ID
		}
		if rec.Name != "" {
			t.state.PluginName = rec.Name
		}
		if rec.Version != "" {
			t.state.Version = rec.Version
		}
	}
	now := t.now().UTC().Format(time.RFC3339Nano)
	t.state.Status = "succeeded"
	t.state.Stage = "completed"
	switch t.state.Action {
	case "upgrade":
		t.state.StageLabel = "升级完成"
		t.appendLogLocked("success", "插件升级完成")
	case "enable":
		t.state.StageLabel = "已启用"
		t.appendLogLocked("success", "插件已启动并完成握手")
	default:
		t.state.StageLabel = "安装完成"
		t.appendLogLocked("success", "插件安装完成，配置后即可启用")
	}
	t.state.Progress = 100
	t.state.SpeedBytesPerSec = 0
	t.state.FinishedAt = now
	t.state.UpdatedAt = now
	t.broadcastLocked()
	t.closeSubsLocked()
}

func (t *installTask) fail(err error) {
	if t == nil {
		return
	}
	errMsg := "安装失败"
	if err != nil {
		errMsg = sanitizeInstallText(err.Error())
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now().UTC().Format(time.RFC3339Nano)
	t.state.Status = "failed"
	t.state.Stage = "failed"
	if t.state.Action == "enable" {
		t.state.StageLabel = "启用失败"
	} else {
		t.state.StageLabel = "安装失败"
	}
	t.state.SpeedBytesPerSec = 0
	t.state.Error = errMsg
	t.state.FinishedAt = now
	t.state.UpdatedAt = now
	t.appendLogLocked("error", errMsg)
	t.broadcastLocked()
	t.closeSubsLocked()
}

func (t *installTask) stageProgress(marketPct, localPct int) int {
	if t != nil && t.state.Source == "marketplace" {
		return marketPct
	}
	return localPct
}

func formatByteSize(n int64) string {
	if n < 0 {
		n = 0
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	suffixes := []string{"KB", "MB", "GB", "TB", "PB"}
	return fmt.Sprintf("%.1f %s", float64(n)/float64(div), suffixes[exp])
}

func (m *Manager) newInstallTaskLocked(pluginID, pluginName, source, action string) *installTask {
	if m.installTasks == nil {
		m.installTasks = make(map[string]*installTask)
	}
	if m.marketInstallTaskID == nil {
		m.marketInstallTaskID = make(map[string]string)
	}
	seq := m.installTaskSeq.Add(1)
	taskID := fmt.Sprintf("ptask-%d-%d", m.now().UnixMilli(), seq)
	task := newInstallTask(m.now, taskID, pluginID, pluginName, source, action)
	m.installTasks[taskID] = task
	m.installTaskOrder = append(m.installTaskOrder, taskID)

	// Prune oldest completed tasks beyond retention cap; never evict running tasks.
	if len(m.installTaskOrder) > maxRetainedInstallTasks {
		kept := make([]string, 0, len(m.installTaskOrder))
		excess := len(m.installTaskOrder) - maxRetainedInstallTasks
		for _, id := range m.installTaskOrder {
			if excess > 0 {
				if existing, ok := m.installTasks[id]; ok {
					st := existing.snapshot()
					if st.Status == "succeeded" || st.Status == "failed" {
						delete(m.installTasks, id)
						for pid, tid := range m.marketInstallTaskID {
							if tid == id {
								delete(m.marketInstallTaskID, pid)
							}
						}
						for pid, tid := range m.enableTaskID {
							if tid == id {
								delete(m.enableTaskID, pid)
							}
						}
						excess--
						continue
					}
				}
			}
			kept = append(kept, id)
		}
		m.installTaskOrder = kept
	}
	return task
}

// GetInstallTask returns the latest state snapshot for a plugin install/upgrade task.
func (m *Manager) GetInstallTask(taskID string) (MarketplaceInstallState, bool) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return MarketplaceInstallState{}, false
	}
	m.marketMu.Lock()
	task := m.installTasks[id]
	m.marketMu.Unlock()
	if task == nil {
		return MarketplaceInstallState{}, false
	}
	return task.snapshot(), true
}

// SubscribeInstallTask returns the initial snapshot, a live update channel, and a cancel function for taskID.
func (m *Manager) SubscribeInstallTask(taskID string) (MarketplaceInstallState, <-chan MarketplaceInstallState, func(), bool) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return MarketplaceInstallState{}, nil, nil, false
	}
	m.marketMu.Lock()
	task := m.installTasks[id]
	m.marketMu.Unlock()
	if task == nil {
		return MarketplaceInstallState{}, nil, nil, false
	}
	snap, ch, cancel := task.subscribe()
	return snap, ch, cancel, true
}

// StartInstallFromArchiveAsync launches an asynchronous local archive install (upload or server path)
// and tracks real-time progress and logs via an install task. cleanup (if non-nil) runs when installation finishes.
func (m *Manager) StartInstallFromArchiveAsync(archivePath, displayName, source string, cleanup func()) (MarketplaceInstallState, error) {
	trimmedPath := strings.TrimSpace(archivePath)
	if trimmedPath == "" {
		if cleanup != nil {
			cleanup()
		}
		return MarketplaceInstallState{}, fmt.Errorf("请提供插件安装包路径")
	}
	if source == "" {
		source = "path"
	}
	name := strings.TrimSpace(displayName)
	if name == "" {
		name = filepath.Base(trimmedPath)
	}

	m.marketMu.Lock()
	task := m.newInstallTaskLocked("", name, source, "install")
	m.marketMu.Unlock()

	if source == "upload" {
		task.log("info", "已接收上传安装包: %s", name)
	} else {
		task.log("info", "准备从服务器路径安装插件包: %s", trimmedPath)
	}

	go func() {
		if cleanup != nil {
			defer cleanup()
		}
		bgCtx, cancel := context.WithTimeout(context.Background(), defaultMarketAsyncTimeout)
		defer cancel()
		rec, err := m.installFromArchiveWithExpectedIDAndTask(bgCtx, trimmedPath, "", task)
		if err != nil {
			task.fail(err)
			return
		}
		task.complete(rec)
	}()

	return task.snapshot(), nil
}
