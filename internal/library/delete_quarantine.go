package library

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const deleteQuarantineDirName = ".yijie-trash"

type quarantinedMove struct {
	Orig   string `json:"orig"`
	Staged string `json:"staged"`
}

type deleteQuarantineManifest struct {
	CreatedAt string            `json:"created_at"`
	LibraryID string            `json:"library_id"`
	Committed bool              `json:"committed"`
	Moves     []quarantinedMove `json:"moves"`
}

type quarantineBatch struct {
	dir          string
	manifest     string
	manifestData deleteQuarantineManifest
	moves        []quarantinedMove
}

// stageQuarantinedMoves moves existing items on the SAME root filesystem into a hidden quarantine
// directory so a DB transaction failure can roll them back via os.Rename. A precomputed manifest is
// persisted before the first rename so even a crash mid-stage can be recovered by a later sweep.
func stageQuarantinedMoves(libraryID string, rootTargets map[string][]string) ([]*quarantineBatch, error) {
	var batches []*quarantineBatch
	sum := make([]byte, 8)
	_, _ = rand.Read(sum)
	sessionID := hex.EncodeToString(sum)

	roots := make([]string, 0, len(rootTargets))
	for r := range rootTargets {
		roots = append(roots, r)
	}
	sort.Strings(roots)

	for _, root := range roots {
		targets := rootTargets[root]
		if len(targets) == 0 {
			continue
		}
		qdir := filepath.Join(root, deleteQuarantineDirName, sessionID)
		if err := os.MkdirAll(qdir, 0o700); err != nil {
			_ = rollbackBatches(batches)
			return nil, err
		}
		mb := &quarantineBatch{dir: qdir, manifest: filepath.Join(qdir, "manifest.json")}
		planned := make([]quarantinedMove, 0, len(targets))
		for i, orig := range targets {
			planned = append(planned, quarantinedMove{
				Orig:   orig,
				Staged: filepath.Join(qdir, fmt.Sprintf("item_%06d", i)),
			})
		}
		m := deleteQuarantineManifest{
			CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
			LibraryID: libraryID,
			Committed: false,
			Moves:     planned,
		}
		if err := writeJSONAtomic(mb.manifest, m); err != nil {
			_ = os.Remove(qdir)
			_ = rollbackBatches(batches)
			return nil, err
		}
		mb.manifestData = m
		batches = append(batches, mb)

		for _, mv := range planned {
			if _, err := os.Lstat(mv.Orig); err != nil {
				if os.IsNotExist(err) {
					continue
				}
				_ = rollbackBatches(batches)
				return nil, err
			}
			if err := os.Rename(mv.Orig, mv.Staged); err != nil {
				_ = rollbackBatches(batches)
				return nil, err
			}
			mb.moves = append(mb.moves, mv)
		}
	}
	return batches, nil
}

// rollbackBatches restores staged paths to their original locations in reverse order and removes
// manifest.json and quarantine dirs ONLY when every staged item was restored and the batch dir has
// no remaining unrestored files. On any restore failure, manifest.json is preserved intact.
func rollbackBatches(batches []*quarantineBatch) error {
	var firstErr error
	recordErr := func(err error) {
		if firstErr == nil && err != nil {
			firstErr = err
		}
	}
	for bi := len(batches) - 1; bi >= 0; bi-- {
		b := batches[bi]
		batchFailed := false
		for i := len(b.moves) - 1; i >= 0; i-- {
			mv := b.moves[i]
			if _, err := os.Lstat(mv.Staged); err != nil {
				if os.IsNotExist(err) {
					continue
				}
				batchFailed = true
				recordErr(err)
				continue
			}
			if _, err := os.Lstat(mv.Orig); err == nil {
				batchFailed = true
				recordErr(errors.New("rollback target path reoccupied: " + mv.Orig))
				continue
			} else if !os.IsNotExist(err) {
				batchFailed = true
				recordErr(err)
				continue
			}
			if err := os.MkdirAll(filepath.Dir(mv.Orig), 0o755); err != nil {
				batchFailed = true
				recordErr(err)
				continue
			}
			if err := os.Rename(mv.Staged, mv.Orig); err != nil {
				batchFailed = true
				recordErr(err)
			}
		}
		_ = os.Remove(b.manifest + ".tmp")
		if batchFailed || batchHasUnrestoredEntries(b.dir) {
			// Keep manifest.json and staged items intact so sweep or operator can recover them.
			continue
		}
		_ = os.Remove(b.manifest)
		_ = os.Remove(b.dir)
		_ = os.Remove(filepath.Dir(b.dir))
	}
	return firstErr
}

// finalizeCommittedBatches atomically marks each quarantine manifest Committed=true (temp+fsync+rename)
// before asynchronously purging the quarantine directories, preventing ghost resurrection on crash.
func finalizeCommittedBatches(batches []*quarantineBatch) {
	toPurge := make([]*quarantineBatch, 0, len(batches))
	for _, b := range batches {
		m := b.manifestData
		m.Committed = true
		if len(b.moves) > 0 {
			m.Moves = b.moves
		}
		if err := writeJSONAtomic(b.manifest, m); err != nil {
			// DB transaction is already committed; if we cannot durably mark Committed=true,
			// purge synchronously to avoid an uncommitted manifest resurrecting deleted files.
			_ = os.RemoveAll(b.dir)
			_ = os.Remove(filepath.Dir(b.dir))
			continue
		}
		toPurge = append(toPurge, b)
	}
	if len(toPurge) == 0 {
		return
	}
	go func(list []*quarantineBatch) {
		for _, b := range list {
			_ = os.RemoveAll(b.dir)
			_ = os.Remove(filepath.Dir(b.dir))
		}
	}(toPurge)
}

// SweepDeleteQuarantine actively recovers leftover quarantine directories across all protected
// library/watch roots. Intended to be invoked once at process startup (minAge=0).
func (s *Service) SweepDeleteQuarantine(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	roots, err := s.loadProtectedRoots(ctx)
	if err != nil {
		return err
	}
	sweepDeleteQuarantineWithMinAge(roots, 0)
	return nil
}

// sweepDeleteQuarantine recovers leftover quarantine directories after a process crash.
// Batches younger than 5 minutes are skipped to avoid touching concurrent in-flight deletions.
func sweepDeleteQuarantine(roots []string) {
	sweepDeleteQuarantineWithMinAge(roots, 5*time.Minute)
}

func sweepDeleteQuarantineWithMinAge(roots []string, minAge time.Duration) {
	var cutoff time.Time
	if minAge > 0 {
		cutoff = time.Now().Add(-minAge)
	}
	seen := make(map[string]bool)
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		cleanRoot := filepath.Clean(r)
		if cleanRoot == "" || cleanRoot == "." {
			continue
		}
		trashRoot := filepath.Join(cleanRoot, deleteQuarantineDirName)
		if seen[trashRoot] {
			continue
		}
		seen[trashRoot] = true
		entries, err := os.ReadDir(trashRoot)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			bdir := filepath.Join(trashRoot, e.Name())
			if minAge > 0 {
				info, iErr := e.Info()
				if iErr != nil || info.ModTime().After(cutoff) {
					continue
				}
			}
			mp := filepath.Join(bdir, "manifest.json")
			raw, rErr := os.ReadFile(mp)
			if rErr != nil {
				// Never RemoveAll a directory whose manifest is missing/unreadable while staged files remain.
				if os.IsNotExist(rErr) && !batchHasUnrestoredEntries(bdir) {
					_ = os.Remove(mp + ".tmp")
					_ = os.Remove(bdir)
				}
				continue
			}
			var m deleteQuarantineManifest
			if json.Unmarshal(raw, &m) != nil {
				// Corrupt manifest: never destroy unrestored files.
				continue
			}
			if m.Committed {
				_ = os.RemoveAll(bdir)
				continue
			}

			// Uncommitted batch: attempt to restore staged files in reverse order.
			allRestored := true
			for i := len(m.Moves) - 1; i >= 0; i-- {
				mv := m.Moves[i]
				if _, sErr := os.Lstat(mv.Staged); sErr != nil {
					if !os.IsNotExist(sErr) {
						allRestored = false
					}
					continue
				}
				if _, oErr := os.Lstat(mv.Orig); os.IsNotExist(oErr) {
					if err := os.MkdirAll(filepath.Dir(mv.Orig), 0o755); err != nil {
						allRestored = false
						continue
					}
					if err := os.Rename(mv.Staged, mv.Orig); err != nil {
						allRestored = false
					}
				} else {
					allRestored = false
				}
			}
			// Only remove manifest & directory once completely emptied; NEVER RemoveAll if files remain.
			if allRestored && !batchHasUnrestoredEntries(bdir) {
				_ = os.Remove(mp)
				_ = os.Remove(mp + ".tmp")
				_ = os.Remove(bdir)
			}
		}
		_ = os.Remove(trashRoot)
	}
}

// batchHasUnrestoredEntries reports whether bdir contains any entry other than manifest.json(.tmp),
// failing closed (returning true) if the directory cannot be read.
func batchHasUnrestoredEntries(bdir string) bool {
	entries, err := os.ReadDir(bdir)
	if err != nil {
		return true
	}
	for _, e := range entries {
		name := e.Name()
		if name != "manifest.json" && name != "manifest.json.tmp" {
			return true
		}
	}
	return false
}

func writeJSONAtomic(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if df, err := os.Open(filepath.Dir(path)); err == nil {
		_ = df.Sync()
		_ = df.Close()
	}
	return nil
}
