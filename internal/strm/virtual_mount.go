package strm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"yijie/internal/crypto"
	"yijie/internal/kernel"
	"yijie/internal/mediautil"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

// VirtualMount represents a native cloud mount synced directly into media_works + media_sources without .strm disk files.
type VirtualMount struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	PluginID        string `json:"plugin_id"`
	RemotePath      string `json:"remote_path"`
	LibraryID       string `json:"library_id,omitempty"`
	TargetLibraryID string `json:"target_library_id,omitempty"`
	Enabled         bool   `json:"enabled"`
	SyncCursor      string `json:"sync_cursor,omitempty"`
	LastSyncAt      string `json:"last_sync_at,omitempty"`
	LastStatus      string `json:"last_status"`
	LastError       string `json:"last_error,omitempty"`
	MountedCount    int    `json:"mounted_count"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

// VirtualMountSyncResult reports counts produced by SyncVirtualMount.
type VirtualMountSyncResult struct {
	MountID    string `json:"mount_id"`
	Mounted    int    `json:"mounted"`
	Updated    int    `json:"updated"`
	Removed    int    `json:"removed"`
	SyncCursor string `json:"sync_cursor,omitempty"`
}

var videoExtensions = map[string]bool{
	".mkv": true, ".mp4": true, ".m4v": true, ".mov": true, ".avi": true,
	".ts": true, ".m2ts": true, ".webm": true, ".flv": true, ".wmv": true, ".iso": true,
}

func isVirtualMediaEntry(e pluginv2.StorageEntry) bool {
	if e.IsDir {
		return false
	}
	if e.TechProfile != nil && (e.TechProfile.Resolution != "" || e.TechProfile.VideoCodec != "" || e.TechProfile.DurationSec > 0) {
		return true
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(e.MimeType)), "video/") {
		return true
	}
	ext := strings.ToLower(path.Ext(strings.TrimSpace(e.Name)))
	return videoExtensions[ext]
}

// CreateVirtualMount registers a new native virtual cloud mount in virtual_mounts.
func (s *Service) CreateVirtualMount(ctx context.Context, m VirtualMount) (*VirtualMount, error) {
	m.Name = strings.TrimSpace(m.Name)
	m.PluginID = strings.TrimSpace(m.PluginID)
	m.RemotePath = cleanVirtualPath(m.RemotePath)
	libID := strings.TrimSpace(m.TargetLibraryID)
	if libID == "" {
		libID = strings.TrimSpace(m.LibraryID)
	}
	m.TargetLibraryID = libID
	m.LibraryID = libID
	if m.Name == "" || m.PluginID == "" {
		return nil, errors.New("name and plugin_id required")
	}

	m.ID = crypto.StableGUID("vmount", m.PluginID+":"+m.RemotePath)
	now := s.now().UTC().Format(time.RFC3339Nano)
	m.LastStatus = "idle"
	m.CreatedAt = now
	m.UpdatedAt = now
	en := 1
	if !m.Enabled {
		en = 0
	}

	var libArg any
	if libID != "" {
		libArg = libID
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO virtual_mounts(id, name, plugin_id, remote_path, target_library_id, enabled, sync_cursor, last_status, last_error, mounted_count, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, '', 'idle', '', 0, ?, ?)
	`, m.ID, m.Name, m.PluginID, m.RemotePath, libArg, en, now, now)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// ListVirtualMounts returns all configured native virtual mounts.
func (s *Service) ListVirtualMounts(ctx context.Context) ([]VirtualMount, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, plugin_id, remote_path, COALESCE(target_library_id, ''), enabled, sync_cursor, COALESCE(last_sync_at, ''), last_status, last_error, mounted_count, created_at, updated_at
		FROM virtual_mounts ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]VirtualMount, 0)
	for rows.Next() {
		var m VirtualMount
		var en int
		if err := rows.Scan(&m.ID, &m.Name, &m.PluginID, &m.RemotePath, &m.TargetLibraryID, &en, &m.SyncCursor, &m.LastSyncAt, &m.LastStatus, &m.LastError, &m.MountedCount, &m.CreatedAt, &m.UpdatedAt); err == nil {
			m.LibraryID = m.TargetLibraryID
			m.Enabled = en != 0
			out = append(out, m)
		}
	}
	return out, rows.Err()
}

// GetVirtualMount fetches one virtual mount by ID.
func (s *Service) GetVirtualMount(ctx context.Context, id string) (*VirtualMount, error) {
	var m VirtualMount
	var en int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, plugin_id, remote_path, COALESCE(target_library_id, ''), enabled, sync_cursor, COALESCE(last_sync_at, ''), last_status, last_error, mounted_count, created_at, updated_at
		FROM virtual_mounts WHERE id = ?
	`, id).Scan(&m.ID, &m.Name, &m.PluginID, &m.RemotePath, &m.TargetLibraryID, &en, &m.SyncCursor, &m.LastSyncAt, &m.LastStatus, &m.LastError, &m.MountedCount, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return nil, err
	}
	m.LibraryID = m.TargetLibraryID
	m.Enabled = en != 0
	return &m, nil
}

// DeleteVirtualMount removes a virtual mount record by ID.
func (s *Service) DeleteVirtualMount(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM virtual_mounts WHERE id = ?`, id)
	return err
}

// SyncVirtualMount synchronizes a virtual_mounts entry directly into WorkGraph (media_works + media_sources)
// via StoragePlugin.WatchChanges (incremental) or ListDir (full crawl) without writing .strm files on disk.
func (s *Service) SyncVirtualMount(ctx context.Context, mountID string) (*VirtualMountSyncResult, error) {
	if s.plugins == nil {
		return nil, errors.New("plugin manager unavailable")
	}

	s.taskMu.Lock()
	runKey := "vmount:" + mountID
	if s.running[runKey] {
		s.taskMu.Unlock()
		return nil, errors.New("该虚拟挂载同步任务正在运行中")
	}
	s.running[runKey] = true
	s.taskMu.Unlock()
	defer func() {
		s.taskMu.Lock()
		delete(s.running, runKey)
		s.taskMu.Unlock()
	}()

	mount, err := s.GetVirtualMount(ctx, mountID)
	if err != nil {
		return nil, err
	}

	wg := s.getWorkGraph()
	res := &VirtualMountSyncResult{MountID: mount.ID, SyncCursor: mount.SyncCursor}

	// 1. Try incremental WatchChanges when we already hold a sync cursor.
	if strings.TrimSpace(mount.SyncCursor) != "" {
		cursor := mount.SyncCursor
		needFull := false
		for {
			wc, wErr := s.plugins.WatchChanges(ctx, mount.PluginID, pluginv2.WatchChangesRequest{
				RootPath: mount.RemotePath,
				Cursor:   cursor,
				Limit:    200,
			})
			if wErr != nil {
				needFull = true
				break
			}
			if wc.ResetRequired {
				needFull = true
				break
			}
			for _, ch := range wc.Changes {
				switch strings.ToLower(strings.TrimSpace(ch.Op)) {
				case pluginv2.ChangeOpDelete:
					if removed, rErr := s.unmountByProviderRef(ctx, wg, mount.PluginID, ch.RemoteRef); rErr == nil && removed {
						res.Removed++
					}
				case pluginv2.ChangeOpUpsert:
					if ch.Entry == nil || !isVirtualMediaEntry(*ch.Entry) {
						continue
					}
					existed := s.sourceExistsByProviderRef(ctx, mount.PluginID, ch.Entry.RemoteRef)
					if err := s.mountVirtualEntry(ctx, wg, *mount, *ch.Entry); err != nil {
						s.updateVirtualMountResult(ctx, mount.ID, "failed", err.Error(), mount.SyncCursor)
						return res, err
					}
					if existed {
						res.Updated++
					} else {
						res.Mounted++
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
			s.updateVirtualMountResult(ctx, mount.ID, "completed", "", res.SyncCursor)
			return res, nil
		}
	}

	// 2. Full ListDir BFS crawl directly into WorkGraph (zero .strm files written).
	type dirItem struct {
		remotePath string
		depth      int
	}
	const maxDepth = 16
	queue := []dirItem{{remotePath: mount.RemotePath, depth: 0}}
	visited := map[string]bool{mount.RemotePath: true}
	var rootChangeCursor string

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		pageCursor := ""
		for {
			resp, lErr := s.plugins.ListDir(ctx, mount.PluginID, pluginv2.ListDirRequest{
				Path:     cur.remotePath,
				Cursor:   pageCursor,
				PageSize: 200,
			})
			if lErr != nil {
				s.updateVirtualMountResult(ctx, mount.ID, "failed", lErr.Error(), mount.SyncCursor)
				return res, lErr
			}
			if cur.depth == 0 && rootChangeCursor == "" && resp.ChangeCursor != "" {
				rootChangeCursor = resp.ChangeCursor
			}
			for _, e := range resp.Entries {
				if e.IsDir {
					if cur.depth >= maxDepth {
						continue
					}
					cleanName := strings.TrimPrefix(strings.TrimSpace(e.Name), "/")
					if cleanName == "" || cleanName == "." || cleanName == ".." {
						continue
					}
					childPath := path.Join(cur.remotePath, cleanName)
					if !visited[childPath] {
						visited[childPath] = true
						queue = append(queue, dirItem{remotePath: childPath, depth: cur.depth + 1})
					}
					continue
				}
				if !isVirtualMediaEntry(e) {
					continue
				}
				existed := s.sourceExistsByProviderRef(ctx, mount.PluginID, e.RemoteRef)
				if err := s.mountVirtualEntry(ctx, wg, *mount, e); err != nil {
					s.updateVirtualMountResult(ctx, mount.ID, "failed", err.Error(), mount.SyncCursor)
					return res, err
				}
				if existed {
					res.Updated++
				} else {
					res.Mounted++
				}
			}
			if !resp.HasMore || resp.NextCursor == "" {
				break
			}
			pageCursor = resp.NextCursor
		}
	}

	res.SyncCursor = rootChangeCursor
	s.updateVirtualMountResult(ctx, mount.ID, "completed", "", res.SyncCursor)
	return res, nil
}

// SyncDueVirtualMounts runs incremental/full virtual mount synchronization for all enabled virtual_mounts
// without writing .strm files on disk, designed to be invoked by the unified KernelScheduler.
func (s *Service) SyncDueVirtualMounts(ctx context.Context, _ time.Time) error {
	if s.db == nil || s.plugins == nil {
		return nil
	}
	mounts, err := s.ListVirtualMounts(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range mounts {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if !m.Enabled {
			continue
		}
		if _, sErr := s.SyncVirtualMount(ctx, m.ID); sErr != nil {
			// Skip already-running mounts cleanly; collect real errors.
			if strings.Contains(sErr.Error(), "正在运行中") {
				continue
			}
			errs = append(errs, fmt.Errorf("virtual mount %s (%s): %w", m.ID, m.Name, sErr))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) mountVirtualEntry(ctx context.Context, wg *kernel.WorkGraph, mount VirtualMount, entry pluginv2.StorageEntry) error {
	fullPath := entry.Name
	if strings.TrimSpace(entry.Path) != "" {
		fullPath = path.Join(entry.Path, entry.Name)
	}
	parsed := mediautil.ParseFilename(fullPath)
	title := strings.TrimSpace(parsed.Title)
	if title == "" {
		title = strings.TrimSuffix(entry.Name, path.Ext(entry.Name))
	}
	if title == "" {
		title = entry.Name
	}

	workKind := kernel.WorkKindMovie
	if strings.EqualFold(parsed.Type, "Episode") {
		workKind = kernel.WorkKindEpisode
	}
	// If this (provider_id, remote_ref) is already mounted onto a Work (e.g. an enriched
	// Acquisition Work with TMDB metadata), reuse that Work instead of creating a duplicate
	// filename-parsed stub Work.
	var workID string
	_ = s.db.QueryRowContext(ctx,
		`SELECT COALESCE(work_id, '') FROM media_sources WHERE provider_id = ? AND remote_ref = ? AND work_id != '' LIMIT 1`,
		mount.PluginID, entry.RemoteRef,
	).Scan(&workID)

	if workID == "" {
		keys := kernel.CanonicalKeys{
			TMDB:     parsed.TMDBID,
			IMDB:     parsed.IMDBID,
			LocalKey: fmt.Sprintf("virtual:%s:%s", mount.PluginID, entry.RemoteRef),
		}
		work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
			Kind:          workKind,
			CanonicalKeys: keys,
			Title:         title,
			Year:          parsed.Year,
			SeasonNumber:  parsed.Season,
			EpisodeNumber: parsed.Episode,
		})
		if err != nil {
			return err
		}
		workID = work.ID
	}

	tp := kernel.TechProfile{
		Container: strings.TrimPrefix(strings.ToLower(path.Ext(entry.Name)), "."),
		SizeBytes: entry.SizeBytes,
	}
	if entry.TechProfile != nil {
		if entry.TechProfile.Container != "" {
			tp.Container = entry.TechProfile.Container
		}
		tp.VideoCodec = entry.TechProfile.VideoCodec
		tp.AudioCodec = entry.TechProfile.AudioCodec
		tp.Resolution = entry.TechProfile.Resolution
		tp.HDR = entry.TechProfile.HDR
		tp.SubtitleTags = append([]string(nil), entry.TechProfile.SubtitleTags...)
		if entry.TechProfile.SizeBytes > 0 {
			tp.SizeBytes = entry.TechProfile.SizeBytes
		}
		if entry.TechProfile.DurationSec > 0 {
			tp.RuntimeTicks = entry.TechProfile.DurationSec * 10_000_000
		}
	}

	_, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:      workID,
		LibraryID:   mount.TargetLibraryID,
		ProviderID:  mount.PluginID,
		SourceKind:  kernel.SourceKindVirtual,
		RemoteRef:   entry.RemoteRef,
		RootPath:    mount.RemotePath,
		FilePath:    fmt.Sprintf("virtual://%s/%s", mount.PluginID, strings.TrimLeft(entry.RemoteRef, "/")),
		TechProfile: tp,
		Priority:    100,
		HealthState: kernel.HealthHealthy,
	})
	return err
}

func (s *Service) sourceExistsByProviderRef(ctx context.Context, providerID, remoteRef string) bool {
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM media_sources WHERE provider_id = ? AND remote_ref = ? AND missing = 0 LIMIT 1`,
		providerID, remoteRef,
	).Scan(&id)
	return err == nil && id != ""
}

func (s *Service) unmountByProviderRef(ctx context.Context, wg *kernel.WorkGraph, providerID, remoteRef string) (bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM media_sources WHERE provider_id = ? AND remote_ref = ? AND missing = 0 LIMIT 1`,
		providerID, remoteRef,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || id == "" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := wg.UnmountSource(ctx, id, false); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) updateVirtualMountResult(ctx context.Context, mountID, status, errMsg, syncCursor string) {
	now := s.now().UTC().Format(time.RFC3339Nano)
	var mountedCount int
	var pluginID, remotePath string
	if err := s.db.QueryRowContext(ctx, `SELECT plugin_id, remote_path FROM virtual_mounts WHERE id = ?`, mountID).Scan(&pluginID, &remotePath); err == nil {
		_ = s.db.QueryRowContext(ctx,
			`SELECT COUNT(1) FROM media_sources WHERE provider_id = ? AND root_path = ? AND source_kind = 'virtual' AND missing = 0`,
			pluginID, remotePath,
		).Scan(&mountedCount)
	}
	_, _ = s.db.ExecContext(ctx, `
		UPDATE virtual_mounts
		SET sync_cursor = ?, last_sync_at = ?, last_status = ?, last_error = ?, mounted_count = ?, updated_at = ?
		WHERE id = ?
	`, syncCursor, now, status, telemetry.RedactSensitive(errMsg), mountedCount, now, mountID)
}

func cleanVirtualPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "/"
	}
	c := path.Clean("/" + s)
	if c == "." {
		return "/"
	}
	return c
}
