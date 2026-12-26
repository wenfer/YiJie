package library

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	dir      string
	manifest string
	moves    []quarantinedMove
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
// quarantine dirs only when empty (never removing orphaned files that could not be restored).
func rollbackBatches(batches []*quarantineBatch) error {
	var firstErr error
	for bi := len(batches) - 1; bi >= 0; bi-- {
		b := batches[bi]
		for i := len(b.moves) - 1; i >= 0; i-- {
			mv := b.moves[i]
			if _, err := os.Lstat(mv.Staged); err != nil {
				continue
			}
			if _, err := os.Lstat(mv.Orig); err == nil {
				if firstErr == nil {
					firstErr = errors.New("rollback target path reoccupied: " + mv.Orig)
				}
				continue
			}
			_ = os.MkdirAll(filepath.Dir(mv.Orig), 0o755)
			if err := os.Rename(mv.Staged, mv.Orig); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		_ = os.Remove(b.manifest)
		_ = os.Remove(b.manifest + ".tmp")
		_ = os.Remove(b.dir)
		_ = os.Remove(filepath.Dir(b.dir))
	}
	return firstErr
}

func finalizeCommittedBatches(batches []*quarantineBatch) {
	for _, b := range batches {
		_ = os.Remove(b.manifest)
		_ = os.Remove(b.manifest + ".tmp")
	}
	go func() {
		for _, b := range batches {
			_ = os.RemoveAll(b.dir)
			_ = os.Remove(filepath.Dir(b.dir))
		}
	}()
}

// sweepDeleteQuarantine recovers leftover quarantine directories after a process crash.
// Batches younger than 5 minutes are skipped to avoid touching concurrent in-flight deletions.
func sweepDeleteQuarantine(roots []string) {
	cutoff := time.Now().Add(-5 * time.Minute)
	seen := make(map[string]bool)
	for _, r := range roots {
		trashRoot := filepath.Join(filepath.Clean(r), deleteQuarantineDirName)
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
			info, iErr := e.Info()
			if iErr != nil || info.ModTime().After(cutoff) {
				continue
			}
			mp := filepath.Join(bdir, "manifest.json")
			if raw, rErr := os.ReadFile(mp); rErr == nil {
				var m deleteQuarantineManifest
				if json.Unmarshal(raw, &m) == nil && !m.Committed {
					for _, mv := range m.Moves {
						if _, sErr := os.Lstat(mv.Staged); sErr != nil {
							continue
						}
						if _, oErr := os.Lstat(mv.Orig); os.IsNotExist(oErr) {
							_ = os.MkdirAll(filepath.Dir(mv.Orig), 0o755)
							_ = os.Rename(mv.Staged, mv.Orig)
						}
					}
				}
			}
			_ = os.RemoveAll(bdir)
		}
		_ = os.Remove(trashRoot)
	}
}

func writeJSONAtomic(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
