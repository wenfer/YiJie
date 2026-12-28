package strm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

// StorageBrowser abstracts StoragePlugin directory traversal for production pluginmgr and unit tests.
type StorageBrowser interface {
	ListDir(ctx context.Context, pluginID string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error)
	WatchChanges(ctx context.Context, pluginID string, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error)
}

type bfsDirNode struct {
	RemotePath string `json:"remote_path"`
	RelLocal   string `json:"rel_local,omitempty"`
	RemoteRef  string `json:"remote_ref,omitempty"`
	Depth      int    `json:"depth"`
	PageCursor string `json:"page_cursor,omitempty"`
}

type bfsCheckpoint struct {
	Queue            []bfsDirNode `json:"queue,omitempty"`
	SeenPaths        []string     `json:"seen_paths,omitempty"`
	SeenIncomplete   bool         `json:"seen_incomplete,omitempty"`
	Visited          []string     `json:"visited,omitempty"`
	RootChangeCursor string       `json:"root_change_cursor,omitempty"`
}

type strmWriteState int

const (
	strmSkipped strmWriteState = iota
	strmCreated
	strmUpdated
)

var knownStrmVideoExt = map[string]bool{
	".mkv": true, ".mp4": true, ".m4v": true, ".mov": true, ".avi": true,
	".ts": true, ".m2ts": true, ".webm": true, ".flv": true, ".wmv": true,
	".mpg": true, ".mpeg": true, ".iso": true, ".rmvb": true,
}

func isSyncableVideoEntry(e pluginv2.StorageEntry, minBytes int64) bool {
	if !isVirtualMediaEntry(e) {
		return false
	}
	if e.SizeBytes > 0 && minBytes > 0 && e.SizeBytes < minBytes {
		return false
	}
	if e.SizeBytes > 0 && e.SizeBytes < 100<<20 {
		stem := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(e.Name), path.Ext(strings.TrimSpace(e.Name))))
		for _, tok := range strings.FieldsFunc(stem, func(r rune) bool {
			return r == '.' || r == '_' || r == '-' || r == ' ' || r == '(' || r == ')' || r == '[' || r == ']'
		}) {
			if tok == "sample" || tok == "trailer" {
				return false
			}
		}
	}
	return true
}

func isRiskControlError(err error) bool {
	if err == nil {
		return false
	}
	// R-G05: structured signals first: kernel sentinel (preserved by pluginmgr
	// sanitizeRPCError) and gRPC ResourceExhausted.
	if errors.Is(err, kernel.ErrRateLimited) || status.Code(err) == codes.ResourceExhausted {
		return true
	}
	lower := strings.ToLower(err.Error())
	// Keep only explicit risk-control / rate-limit tokens. Broad substrings such
	// as "403"/"405"/"验证" misclassified ordinary errors (bad file ids, partial
	// auth messages) into a 24h circuit breaker.
	for _, kw := range []string{
		"too many requests", "rate limit", "rate_limit", "ratelimit",
		"quota exceeded", "quota_exceeded", "risk_control", "risk-control",
		"captcha", "验证码", "风控", "限流", "频繁",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func isUnimplementedError(err error) bool {
	if err == nil {
		return false
	}
	if status.Code(err) == codes.Unimplemented {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "unimplemented") || strings.Contains(lower, "not implemented")
}

func sanitizeLocalName(raw string) string {
	name := strings.TrimSpace(raw)
	name = strings.ReplaceAll(name, "\\", "_")
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, "..", "_")
	name = filepath.Base(name)
	if name == "." || name == ".." || name == string(filepath.Separator) {
		return ""
	}
	return name
}

func isPathWithinDir(target, root string) bool {
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func stableRefHash(ref string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(ref)))
	return hex.EncodeToString(sum[:])[:10]
}

func pickStrmFileName(safeName, remoteRef string, usedInDir map[string]string) string {
	ext := filepath.Ext(safeName)
	base := safeName
	if knownStrmVideoExt[strings.ToLower(ext)] {
		base = strings.TrimSuffix(safeName, ext)
	}
	cand := base + ".strm"
	if prevRef, exists := usedInDir[cand]; exists && prevRef != remoteRef {
		// R-G05 (B2-10): deterministic hash suffix instead of order-dependent
		// fallback names, so colliding basenames do not flip across sync rounds.
		h := stableRefHash(remoteRef)
		cand = base + "_" + h + ".strm"
		for i := 1; ; i++ {
			prev, taken := usedInDir[cand]
			if !taken || prev == remoteRef {
				break
			}
			cand = fmt.Sprintf("%s_%s_%d.strm", base, h, i)
		}
	}
	usedInDir[cand] = remoteRef
	return cand
}

// sanitizeStrmSingleLine removes ASCII control characters (CR/LF, DEL and
// other C0 controls) so a crafted remote path or plugin id can never inject
// extra lines into the single-URL-line .strm format (R-G10, CWE-93).
func sanitizeStrmSingleLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// sanitizeStrmContainer restricts .strm metadata container names to lowercase
// ASCII alphanumerics ([a-z0-9]) so crafted plugin tech profiles or extensions
// cannot inject newlines or forged metadata fields into the .strm file.
func sanitizeStrmContainer(raw string) string {
	s := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if s == "" {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return ""
		}
	}
	return s
}

func buildStrmContent(pluginID string, e pluginv2.StorageEntry) string {
	ref := sanitizeStrmSingleLine(strings.TrimLeft(strings.TrimSpace(e.RemoteRef), "/"))
	pluginID = sanitizeStrmSingleLine(strings.TrimSpace(pluginID))
	container := ""
	if e.TechProfile != nil && strings.TrimSpace(e.TechProfile.Container) != "" {
		container = sanitizeStrmContainer(e.TechProfile.Container)
	}
	if container == "" {
		container = sanitizeStrmContainer(path.Ext(strings.TrimSpace(e.Name)))
	}
	if container == "" || container == "strm" {
		container = "mp4"
	}
	size := e.SizeBytes
	if size == 0 && e.TechProfile != nil && e.TechProfile.SizeBytes > 0 {
		size = e.TechProfile.SizeBytes
	}
	var b strings.Builder
	fmt.Fprintf(&b, "plugin://%s/%s\n", pluginID, ref)
	fmt.Fprintf(&b, "# yijie-meta: container=%s size=%d mtime=%d\n", container, size, e.ModifiedUnix)
	return b.String()
}

func writeStrmAtomic(strmPath, content string, remoteModUnix int64) (strmWriteState, error) {
	dir := filepath.Dir(strmPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return strmSkipped, err
	}
	existed := false
	var oldModTime time.Time
	if info, err := os.Lstat(strmPath); err == nil {
		existed = true
		oldModTime = info.ModTime()
		if existing, rErr := os.ReadFile(strmPath); rErr == nil && bytes.Equal(existing, []byte(content)) {
			return strmSkipped, nil
		}
	}

	tmpFile, err := os.CreateTemp(dir, ".yijie-strm-*.tmp")
	if err != nil {
		return strmSkipped, err
	}
	tmpName := tmpFile.Name()
	_, wErr := tmpFile.WriteString(content)
	cErr := tmpFile.Close()
	if wErr != nil || cErr != nil {
		_ = os.Remove(tmpName)
		if wErr != nil {
			return strmSkipped, wErr
		}
		return strmSkipped, cErr
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return strmSkipped, err
	}
	if err := os.Rename(tmpName, strmPath); err != nil {
		_ = os.Remove(tmpName)
		return strmSkipped, err
	}

	if remoteModUnix > 0 {
		target := time.Unix(remoteModUnix, 0).UTC()
		if existed && oldModTime.Unix() == target.Unix() {
			target = target.Add(time.Second)
		}
		_ = os.Chtimes(strmPath, target, target)
	} else if existed && oldModTime.Unix() == time.Now().UTC().Unix() {
		target := oldModTime.Add(time.Second)
		_ = os.Chtimes(strmPath, target, target)
	}

	if existed {
		return strmUpdated, nil
	}
	return strmCreated, nil
}

func pruneEmptyDirs(dir, stopAt string) {
	cleanStop := filepath.Clean(stopAt)
	cur := filepath.Clean(dir)
	for cur != cleanStop && isPathWithinDir(cur, cleanStop) {
		entries, err := os.ReadDir(cur)
		if err != nil || len(entries) > 0 {
			return
		}
		if os.Remove(cur) != nil {
			return
		}
		cur = filepath.Dir(cur)
	}
}

func parsePluginStrmRef(filePath, pluginID string) (string, bool) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", false
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	if n <= 0 {
		return "", false
	}
	firstLine := string(buf[:n])
	if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
		firstLine = firstLine[:idx]
	}
	firstLine = strings.TrimSpace(firstLine)
	prefix := "plugin://" + strings.TrimSpace(pluginID) + "/"
	if !strings.HasPrefix(firstLine, prefix) {
		return "", false
	}
	return strings.TrimPrefix(firstLine, prefix), true
}

func loadExistingStrmRefsInDir(dir, pluginID string) map[string]string {
	used := make(map[string]string)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return used
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".strm") {
			continue
		}
		if ref, ok := parsePluginStrmRef(filepath.Join(dir, entry.Name()), pluginID); ok && ref != "" {
			used[entry.Name()] = ref
		}
	}
	return used
}

func safeCleanupStaleStrms(root, pluginID string, seen map[string]bool, maxEmptyWipe int) (deleted int, skipped bool, reason string) {
	cleanRoot := filepath.Clean(root)
	var stalePaths []string
	totalOwned := 0
	_ = filepath.WalkDir(cleanRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != cleanRoot && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".strm") {
			return nil
		}
		if _, ok := parsePluginStrmRef(p, pluginID); !ok {
			return nil
		}
		totalOwned++
		rel, rErr := filepath.Rel(cleanRoot, p)
		if rErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if !seen[rel] {
			stalePaths = append(stalePaths, p)
		}
		return nil
	})
	if len(seen) == 0 && maxEmptyWipe > 0 && len(stalePaths) > maxEmptyWipe {
		return 0, true, fmt.Sprintf("远端返回空列表且本地存在 %d 个 .strm（阈值 %d）", len(stalePaths), maxEmptyWipe)
	}
	// R-G05: partial/truncated remote listings must not wipe most local files.
	// Skip cleanup entirely when this round's seen set is below 80% of the
	// pre-cleanup owned file count (only for non-trivial directories).
	if totalOwned >= 5 && len(seen)*100 < totalOwned*80 {
		return 0, true, fmt.Sprintf("本轮远端可见 %d 个条目，低于上轮本地 %d 个的 80%%", len(seen), totalOwned)
	}
	deleted = 0
	var toPrune []string
	for _, p := range stalePaths {
		if os.Remove(p) == nil {
			deleted++
			toPrune = append(toPrune, filepath.Dir(p))
		}
	}
	for _, d := range toPrune {
		pruneEmptyDirs(d, cleanRoot)
	}
	return deleted, false, ""
}

func (s *Service) handleSyncRiskControl(ctx context.Context, mount VirtualMount, err error, checkpointJSON string) (time.Duration, time.Time) {
	now := s.now().UTC()
	nextErrors := mount.ConsecutiveErrors + 1
	var delay time.Duration
	if rb := s.getRateBudget(); rb != nil {
		delay = rb.RecordRateLimit(mount.PluginID, 0)
	} else {
		delay = 15 * time.Minute
		for i := 1; i < nextErrors && delay < 24*time.Hour; i++ {
			delay *= 4
		}
		if delay > 24*time.Hour {
			delay = 24 * time.Hour
		}
	}
	until := now.Add(delay)
	safeErr := telemetry.RedactSensitive(err.Error())
	s.persistMountOutcome(ctx, mountOutcome{
		mountID:           mount.ID,
		status:            "rate_limited",
		errMsg:            safeErr,
		syncCursor:        mount.SyncCursor,
		nextRetryAt:       until.Format(time.RFC3339Nano),
		consecutiveErrors: nextErrors,
		checkpointJSON:    checkpointJSON,
		initialDone:       mount.InitialSyncCompleted,
	})
	if s.events != nil {
		s.events.RecordAlert(ctx, "warning", "cloud_sync", "CLOUD_RATE_LIMITED",
			fmt.Sprintf("网盘目录「%s」(%s) 触发限流/风控，已暂停同步并进入冷却退避（至 %s）: %s",
				mount.Name, mount.PluginID, until.Format("2006-01-02 15:04:05 UTC"), safeErr))
	}
	if bus := s.getEventBus(); bus != nil {
		bus.Publish(kernel.TopicProviderRateLimited, kernel.ProviderRateLimitedEvent{
			ProviderID:        mount.PluginID,
			MountID:           mount.ID,
			MountName:         mount.Name,
			Reason:            safeErr,
			RetryAfter:        delay,
			BackoffUntil:      until,
			ConsecutiveErrors: nextErrors,
		})
	}
	return delay, until
}

func (s *Service) handleSyncTransientError(ctx context.Context, mount VirtualMount, err error, checkpointJSON string) {
	now := s.now().UTC()
	nextErrors := mount.ConsecutiveErrors + 1
	delay := 5 * time.Minute
	for i := 1; i < nextErrors && delay < time.Hour; i++ {
		delay *= 2
	}
	if delay > time.Hour {
		delay = time.Hour
	}
	until := now.Add(delay)
	s.persistMountOutcome(ctx, mountOutcome{
		mountID:           mount.ID,
		status:            "failed",
		errMsg:            telemetry.RedactSensitive(err.Error()),
		syncCursor:        mount.SyncCursor,
		nextRetryAt:       until.Format(time.RFC3339Nano),
		consecutiveErrors: nextErrors,
		checkpointJSON:    checkpointJSON,
		initialDone:       mount.InitialSyncCompleted,
	})
}

func encodeCheckpoint(cp bfsCheckpoint) string {
	b, err := json.Marshal(cp)
	if err != nil {
		return ""
	}
	return string(b)
}

func decodeCheckpoint(raw string) (bfsCheckpoint, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return bfsCheckpoint{}, false
	}
	var cp bfsCheckpoint
	if err := json.Unmarshal([]byte(trimmed), &cp); err != nil || len(cp.Queue) == 0 {
		return bfsCheckpoint{}, false
	}
	return cp, true
}

func (s *Service) syncVirtualMountToStrm(ctx context.Context, browser StorageBrowser, mount VirtualMount, mode string) (*VirtualMountSyncResult, error) {
	res := &VirtualMountSyncResult{
		MountID:      mount.ID,
		SyncCursor:   mount.SyncCursor,
		SyncMode:     SyncModeStrm,
		LocalStrmDir: mount.LocalStrmDir,
	}
	if strings.TrimSpace(mount.LocalStrmDir) == "" {
		err := errors.New("local_strm_dir 不能为空")
		s.handleSyncTransientError(ctx, mount, err, mount.SyncCheckpointJSON)
		return res, err
	}
	if err := os.MkdirAll(mount.LocalStrmDir, 0o755); err != nil {
		s.handleSyncTransientError(ctx, mount, err, mount.SyncCheckpointJSON)
		return res, err
	}
	if err := library.ValidateDirAccessible(mount.LocalStrmDir, true); err != nil {
		s.handleSyncTransientError(ctx, mount, err, mount.SyncCheckpointJSON)
		return res, err
	}

	minBytes := s.getMinVideoBytes()
	maxPages := s.getMaxPagesPerPass()
	wasInitial := !mount.InitialSyncCompleted

	// 1. Try incremental WatchChanges when not forcing full crawl and no resumable checkpoint is pending.
	if mode != "full" && strings.TrimSpace(mount.SyncCursor) != "" && strings.TrimSpace(mount.SyncCheckpointJSON) == "" {
		cursor := mount.SyncCursor
		needFull := false
		usedByDir := make(map[string]map[string]string)
		for {
			if ctx.Err() != nil {
				s.persistMountOutcome(context.Background(), mountOutcome{
					mountID:        mount.ID,
					status:         "cancelled",
					errMsg:         ctx.Err().Error(),
					syncCursor:     cursor,
					checkpointJSON: mount.SyncCheckpointJSON,
					initialDone:    mount.InitialSyncCompleted,
				})
				return res, ctx.Err()
			}
			// R-M14: per-RPC pacing now happens inside Manager.ListDir /
			// WatchChanges so sync, playback and manual browsing share one
			// RateBudget choke point without double token consumption.
			wc, wErr := browser.WatchChanges(ctx, mount.PluginID, pluginv2.WatchChangesRequest{
				RootPath: mount.RemotePath,
				Cursor:   cursor,
				Limit:    200,
			})
			res.PagesFetched++
			if wErr != nil {
				if errors.Is(wErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
					s.persistMountOutcome(context.Background(), mountOutcome{
						mountID:        mount.ID,
						status:         "cancelled",
						errMsg:         wErr.Error(),
						syncCursor:     cursor,
						checkpointJSON: mount.SyncCheckpointJSON,
						initialDone:    mount.InitialSyncCompleted,
					})
					return res, wErr
				}
				if isRiskControlError(wErr) {
					res.RateLimited = true
					s.handleSyncRiskControl(ctx, mount, wErr, "")
					return res, wErr
				}
				if isUnimplementedError(wErr) {
					if mode == "incremental" && mount.InitialSyncCompleted {
						s.persistMountOutcome(ctx, mountOutcome{
							mountID:     mount.ID,
							status:      "completed",
							success:     true,
							errMsg:      "插件未实现增量监听，已跳过增量同步（请手动执行全部重扫或配置低频周期）",
							syncCursor:  mount.SyncCursor,
							initialDone: true,
						})
						return res, nil
					}
					needFull = true
					break
				}
				s.handleSyncTransientError(ctx, mount, wErr, "")
				return res, wErr
			}
			if rb := s.getRateBudget(); rb != nil {
				rb.RecordSuccess(mount.PluginID)
			}
			if wc.ResetRequired {
				if mode == "incremental" && mount.InitialSyncCompleted {
					s.persistMountOutcome(ctx, mountOutcome{
						mountID:     mount.ID,
						status:      "completed",
						success:     true,
						errMsg:      "增量游标已过期，等待下次全部重扫",
						syncCursor:  "",
						initialDone: true,
					})
					return res, nil
				}
				needFull = true
				break
			}
			for _, ch := range wc.Changes {
				switch strings.ToLower(strings.TrimSpace(ch.Op)) {
				case pluginv2.ChangeOpDelete:
					res.Deleted += s.removeStrmByRemoteRef(ctx, mount, ch.RemoteRef)
				case pluginv2.ChangeOpUpsert:
					if ch.Entry == nil || !isSyncableVideoEntry(*ch.Entry, minBytes) {
						continue
					}
					relLocalDir := computeRelativeLocalDir(mount.RemotePath, ch.Entry.Path)
					outDir := mount.LocalStrmDir
					if relLocalDir != "" {
						outDir = filepath.Join(mount.LocalStrmDir, relLocalDir)
					}
					if !isPathWithinDir(outDir, mount.LocalStrmDir) {
						continue
					}
					used := usedByDir[outDir]
					if used == nil {
						used = loadExistingStrmRefsInDir(outDir, mount.PluginID)
						usedByDir[outDir] = used
					}
					safeName := sanitizeLocalName(ch.Entry.Name)
					if safeName == "" {
						continue
					}
					strmName := pickStrmFileName(safeName, ch.Entry.RemoteRef, used)
					strmPath := filepath.Join(outDir, strmName)
					state, stErr := writeStrmAtomic(strmPath, buildStrmContent(mount.PluginID, *ch.Entry), ch.Entry.ModifiedUnix)
					if stErr != nil {
						continue
					}
					switch state {
					case strmCreated:
						res.Generated++
						res.Mounted++
					case strmUpdated:
						res.Updated++
					default:
						res.Skipped++
					}
				}
			}
			if wc.NextCursor != "" {
				cursor = wc.NextCursor
			}
			if !wc.HasMore {
				res.SyncCursor = cursor
				break
			}
		}
		if !needFull {
			s.triggerLocalStrmScan(ctx, mount, res, wasInitial)
			s.persistMountOutcome(ctx, mountOutcome{
				mountID:     mount.ID,
				status:      "completed",
				success:     true,
				syncCursor:  res.SyncCursor,
				initialDone: true,
			})
			return res, nil
		}
	}

	// 2. Full / resumable BFS crawl mirroring cloud directory tree into local .strm files.
	var cp bfsCheckpoint
	if mode != "full" {
		cp, _ = decodeCheckpoint(mount.SyncCheckpointJSON)
	}
	if len(cp.Queue) == 0 {
		cp = bfsCheckpoint{
			Queue:   []bfsDirNode{{RemotePath: mount.RemotePath, RelLocal: "", Depth: 0}},
			Visited: []string{mount.RemotePath},
		}
	}
	visited := make(map[string]bool, len(cp.Visited)+16)
	for _, v := range cp.Visited {
		visited[v] = true
	}
	seenIncomplete := cp.SeenIncomplete
	seenSet := make(map[string]bool, len(cp.SeenPaths)+64)
	for _, p := range cp.SeenPaths {
		seenSet[p] = true
	}

	buildCP := func(queue []bfsDirNode) bfsCheckpoint {
		var seenList []string
		if !seenIncomplete {
			seenList = make([]string, 0, len(seenSet))
			for p := range seenSet {
				seenList = append(seenList, p)
			}
		}
		visitedList := make([]string, 0, len(visited))
		for v := range visited {
			visitedList = append(visitedList, v)
		}
		return bfsCheckpoint{
			Queue:            queue,
			SeenPaths:        seenList,
			SeenIncomplete:   seenIncomplete,
			Visited:          visitedList,
			RootChangeCursor: cp.RootChangeCursor,
		}
	}

	const maxDepth = 16
	queue := cp.Queue
	dirsProcessed := 0

	for len(queue) > 0 {
		cur := queue[0]
		restQueue := queue[1:]
		// R-G05: preload existing local refs so collision-hash naming stays
		// stable across rounds regardless of plugin entry order.
		dirOut := mount.LocalStrmDir
		if cur.RelLocal != "" {
			dirOut = filepath.Join(mount.LocalStrmDir, cur.RelLocal)
		}
		usedInDir := loadExistingStrmRefsInDir(dirOut, mount.PluginID)

		for {
			if ctx.Err() != nil {
				pending := append([]bfsDirNode{cur}, restQueue...)
				s.persistMountOutcome(context.Background(), mountOutcome{
					mountID:        mount.ID,
					status:         "cancelled",
					errMsg:         ctx.Err().Error(),
					syncCursor:     mount.SyncCursor,
					checkpointJSON: trimCheckpointJSON(buildCP(pending), checkpointMaxJSONBytes),
					initialDone:    mount.InitialSyncCompleted,
				})
				return res, ctx.Err()
			}
			if res.PagesFetched >= maxPages {
				pending := append([]bfsDirNode{cur}, restQueue...)
				res.PausedAtCheckpoint = true
				s.triggerLocalStrmScan(ctx, mount, res, wasInitial)
				s.persistMountOutcome(ctx, mountOutcome{
					mountID:        mount.ID,
					status:         "paused",
					errMsg:         fmt.Sprintf("已达单次分页上限（%d 页），已保存断点，下次同步将续扫", maxPages),
					syncCursor:     mount.SyncCursor,
					checkpointJSON: trimCheckpointJSON(buildCP(pending), checkpointMaxJSONBytes),
					initialDone:    mount.InitialSyncCompleted,
				})
				return res, nil
			}
			// R-M14: pacing moved into Manager.ListDir (single RateBudget choke point).
			resp, lErr := browser.ListDir(ctx, mount.PluginID, pluginv2.ListDirRequest{
				Path:      cur.RemotePath,
				RemoteRef: cur.RemoteRef,
				Cursor:    cur.PageCursor,
				PageSize:  defaultDirPageSize,
			})
			res.PagesFetched++
			if lErr != nil {
				pending := append([]bfsDirNode{cur}, restQueue...)
				cpRaw := trimCheckpointJSON(buildCP(pending), checkpointMaxJSONBytes)
				if errors.Is(lErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
					s.persistMountOutcome(context.Background(), mountOutcome{
						mountID:        mount.ID,
						status:         "cancelled",
						errMsg:         lErr.Error(),
						syncCursor:     mount.SyncCursor,
						checkpointJSON: cpRaw,
						initialDone:    mount.InitialSyncCompleted,
					})
					return res, lErr
				}
				if isRiskControlError(lErr) {
					res.RateLimited = true
					s.handleSyncRiskControl(ctx, mount, lErr, cpRaw)
					return res, lErr
				}
				s.handleSyncTransientError(ctx, mount, lErr, cpRaw)
				return res, lErr
			}
			if rb := s.getRateBudget(); rb != nil {
				rb.RecordSuccess(mount.PluginID)
			}
			if cur.Depth == 0 && cp.RootChangeCursor == "" && resp.ChangeCursor != "" {
				cp.RootChangeCursor = resp.ChangeCursor
			}

			for _, e := range resp.Entries {
				if e.IsDir {
					if cur.Depth >= maxDepth {
						continue
					}
					cleanName := strings.TrimPrefix(strings.TrimSpace(e.Name), "/")
					if cleanName == "" || cleanName == "." || cleanName == ".." {
						continue
					}
					childRemote := path.Join(cur.RemotePath, cleanName)
					if visited[childRemote] {
						continue
					}
					safeDir := sanitizeLocalName(cleanName)
					if safeDir == "" {
						continue
					}
					visited[childRemote] = true
					restQueue = append(restQueue, bfsDirNode{
						RemotePath: childRemote,
						RelLocal:   filepath.Join(cur.RelLocal, safeDir),
						RemoteRef:  strings.TrimSpace(e.RemoteRef),
						Depth:      cur.Depth + 1,
					})
					continue
				}
				if !isSyncableVideoEntry(e, minBytes) {
					continue
				}
				safeName := sanitizeLocalName(e.Name)
				if safeName == "" {
					continue
				}
				outDir := mount.LocalStrmDir
				if cur.RelLocal != "" {
					outDir = filepath.Join(mount.LocalStrmDir, cur.RelLocal)
				}
				if !isPathWithinDir(outDir, mount.LocalStrmDir) {
					continue
				}
				strmName := pickStrmFileName(safeName, e.RemoteRef, usedInDir)
				strmPath := filepath.Join(outDir, strmName)
				relStrm, rErr := filepath.Rel(mount.LocalStrmDir, strmPath)
				if rErr == nil {
					seenSet[filepath.ToSlash(relStrm)] = true
				}
				state, stErr := writeStrmAtomic(strmPath, buildStrmContent(mount.PluginID, e), e.ModifiedUnix)
				if stErr != nil {
					continue
				}
				switch state {
				case strmCreated:
					res.Generated++
					res.Mounted++
				case strmUpdated:
					res.Updated++
				default:
					res.Skipped++
				}
			}

			if !resp.HasMore || resp.NextCursor == "" {
				break
			}
			cur.PageCursor = resp.NextCursor
		}

		queue = restQueue
		dirsProcessed++
		if dirsProcessed%maxCheckpointIntervalDirs == 0 && len(queue) > 0 {
			s.persistMountCheckpoint(ctx, mount.ID, trimCheckpointJSON(buildCP(queue), checkpointMaxJSONBytes))
		}
	}

	// Full traversal succeeded with zero errors: remove stale .strm files belonging strictly to this plugin,
	// unless the resumed checkpoint had dropped SeenPaths, another enabled mount for the same plugin
	// shares LocalStrmDir, or the mass-wipe circuit breaker triggers.
	if seenIncomplete {
		if s.events != nil {
			s.events.RecordAlert(ctx, "warn", "strm_sync", "STRM_CLEANUP_SKIPPED_INCOMPLETE_SEEN",
				fmt.Sprintf("挂载 %s 续扫断点曾裁剪已见路径集合，本轮已跳过过期 .strm 清理以防误删", mount.Name))
		}
	} else if !s.hasSiblingMountOnSameDir(ctx, mount) {
		deleted, skippedMassWipe, skipReason := safeCleanupStaleStrms(mount.LocalStrmDir, mount.PluginID, seenSet, 50)
		res.Deleted = deleted
		res.Removed = deleted
		if skippedMassWipe && s.events != nil {
			s.events.RecordAlert(ctx, "warn", "strm_sync", "STRM_MASS_WIPE_SKIPPED",
				fmt.Sprintf("挂载 %s 已触发 .strm 防误清保护（%s），本轮未删除任何本地 .strm", mount.Name, skipReason))
		}
	}
	res.SyncCursor = cp.RootChangeCursor
	s.triggerLocalStrmScan(ctx, mount, res, wasInitial)

	nowStr := s.now().UTC().Format(time.RFC3339Nano)
	s.persistMountOutcome(ctx, mountOutcome{
		mountID:        mount.ID,
		status:         "completed",
		success:        true,
		syncCursor:     res.SyncCursor,
		lastFullSyncAt: nowStr,
		checkpointJSON: "",
		initialDone:    true,
	})
	return res, nil
}

func (s *Service) triggerLocalStrmScan(ctx context.Context, mount VirtualMount, res *VirtualMountSyncResult, isInitial bool) {
	if s.libSvc == nil || strings.TrimSpace(mount.TargetLibraryID) == "" {
		return
	}
	if res.Generated == 0 && res.Updated == 0 && res.Deleted == 0 && !isInitial {
		return
	}
	_, _ = s.libSvc.ScanLibraryWithOptions(ctx, mount.TargetLibraryID, library.ScanOptions{
		Trigger:      "cloud_sync",
		BatchID:      mount.ID + ":" + s.now().UTC().Format(time.RFC3339Nano),
		InitialSync:  isInitial,
		ProviderHint: mount.PluginID,
	})
}

func (s *Service) hasSiblingMountOnSameDir(ctx context.Context, mount VirtualMount) bool {
	if s.db == nil || strings.TrimSpace(mount.LocalStrmDir) == "" {
		return false
	}
	var cnt int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM virtual_mounts WHERE id != ? AND enabled = 1 AND sync_mode = 'strm' AND plugin_id = ? AND local_strm_dir = ?`,
		mount.ID, mount.PluginID, mount.LocalStrmDir,
	).Scan(&cnt)
	return err == nil && cnt > 0
}

func (s *Service) removeStrmByRemoteRef(ctx context.Context, mount VirtualMount, remoteRef string) int {
	if s.db == nil || strings.TrimSpace(remoteRef) == "" || strings.TrimSpace(mount.LocalStrmDir) == "" {
		return 0
	}
	query := `SELECT file_path FROM media_sources WHERE provider_id = ? AND remote_ref = ? AND kind = 'virtual_strm'`
	args := []any{mount.PluginID, remoteRef}
	if libID := strings.TrimSpace(mount.TargetLibraryID); libID != "" {
		query += ` AND library_id = ?`
		args = append(args, libID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0
	}
	var paths []string
	for rows.Next() {
		var fp string
		if rows.Scan(&fp) == nil && fp != "" {
			paths = append(paths, fp)
		}
	}
	_ = rows.Close()

	deleted := 0
	for _, fp := range paths {
		if !isPathWithinDir(fp, mount.LocalStrmDir) {
			continue
		}
		if os.Remove(fp) == nil {
			deleted++
			pruneEmptyDirs(filepath.Dir(fp), mount.LocalStrmDir)
		}
	}
	return deleted
}

func computeRelativeLocalDir(mountRoot, entryPath string) string {
	ep := strings.TrimSpace(entryPath)
	if ep == "" {
		return ""
	}
	cleanRoot := cleanVirtualPath(mountRoot)
	cleanEntry := cleanVirtualPath(ep)
	rel := cleanEntry
	if cleanRoot != "/" {
		if strings.HasPrefix(cleanEntry, cleanRoot+"/") {
			rel = strings.TrimPrefix(cleanEntry, cleanRoot+"/")
		} else if cleanEntry == cleanRoot {
			return ""
		}
	} else {
		rel = strings.TrimPrefix(cleanEntry, "/")
	}
	if rel == "" {
		return ""
	}
	parts := strings.Split(rel, "/")
	safeParts := make([]string, 0, len(parts))
	for _, p := range parts {
		sp := sanitizeLocalName(p)
		if sp != "" {
			safeParts = append(safeParts, sp)
		}
	}
	return filepath.Join(safeParts...)
}
