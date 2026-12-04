package cfgpkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
)

const (
	UnifiedFormatName    = "yijie.unified.backup"
	UnifiedFormatVersion = "1.0"
	maxUnifiedArchiveRaw = 256 * 1024 * 1024
)

// UnifiedBackupManifest describes the contents and integrity digests of a D53 unified backup bundle.
type UnifiedBackupManifest struct {
	Format         string `json:"format"`
	FormatVersion  string `json:"format_version"`
	AppName        string `json:"app_name"`
	AppVersion     string `json:"app_version"`
	SchemaVersion  int    `json:"schema_version"`
	CreatedAtUTC   string `json:"created_at_utc"`
	DBFilename     string `json:"db_filename"`
	DBSHA256       string `json:"db_sha256"`
	DBSizeBytes    int64  `json:"db_size_bytes"`
	ConfigFilename string `json:"config_filename"`
	ConfigSHA256   string `json:"config_sha256"`
}

// UnifiedPreflightReport summarizes compatibility, checksum, SQLite integrity, and pending refills (D53).
type UnifiedPreflightReport struct {
	Valid              bool                   `json:"valid"`
	Manifest           UnifiedBackupManifest  `json:"manifest"`
	ConfigPreflight    PreflightReport        `json:"config_preflight"`
	PendingCredentials []CredentialPrompt     `json:"pending_credentials"`
	DBIntegrityOK      bool                   `json:"db_integrity_ok"`
	Warnings           []string               `json:"warnings,omitempty"`
	Errors             []string               `json:"errors,omitempty"`
}

// UnifiedRestoreReport summarizes the outcome of importing a unified backup bundle (D53).
type UnifiedRestoreReport struct {
	PreRestoreBackupPath string               `json:"pre_restore_backup_path,omitempty"`
	StagedDBPath         string               `json:"staged_db_path"`
	TargetDBPath         string               `json:"target_db_path"`
	ConfigImport         ImportReport         `json:"config_import"`
	RemainingPrompts     []CredentialPrompt   `json:"remaining_prompts,omitempty"`
	Message              string               `json:"message"`
}

// ExportUnifiedBackup packages an online VACUUM INTO SQLite snapshot, a sanitized ConfigBundle,
// and integrity manifest metadata into a single .tar.gz archive (D53 / DEC-17).
func (s *Service) ExportUnifiedBackup(ctx context.Context) ([]byte, *UnifiedBackupManifest, error) {
	if s.db == nil || s.cfg == nil {
		return nil, nil, errors.New("db/config service uninitialized")
	}

	tmpDir, err := os.MkdirTemp("", "yijie-unified-exp-*")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(tmpDir)

	snapPath := filepath.Join(tmpDir, "yijie.db")
	escaped := strings.ReplaceAll(snapPath, "'", "''")
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO '"+escaped+"'"); err != nil {
		return nil, nil, fmt.Errorf("create sqlite snapshot failed: %w", err)
	}
	if err := db.VerifyBackupIntegrity(ctx, snapPath); err != nil {
		return nil, nil, err
	}
	dbBytes, err := os.ReadFile(snapPath)
	if err != nil {
		return nil, nil, err
	}
	schemaVer, _ := db.CurrentSchemaVersion(ctx, s.db)

	bundle, err := s.Export(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("export sanitized config bundle failed: %w", err)
	}
	cfgBytes, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return nil, nil, err
	}

	dbSum := sha256.Sum256(dbBytes)
	cfgSum := sha256.Sum256(cfgBytes)
	manifest := UnifiedBackupManifest{
		Format:         UnifiedFormatName,
		FormatVersion:  UnifiedFormatVersion,
		AppName:        config.AppName,
		AppVersion:     config.AppVersion,
		SchemaVersion:  schemaVer,
		CreatedAtUTC:   time.Now().UTC().Format(time.RFC3339),
		DBFilename:     "yijie.db",
		DBSHA256:       hex.EncodeToString(dbSum[:]),
		DBSizeBytes:    int64(len(dbBytes)),
		ConfigFilename: "config_bundle.json",
		ConfigSHA256:   hex.EncodeToString(cfgSum[:]),
	}
	manBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, nil, err
	}

	var out bytes.Buffer
	gw := gzip.NewWriter(&out)
	tw := tar.NewWriter(gw)
	writeEntry := func(name string, payload []byte) error {
		hdr := &tar.Header{
			Name:    name,
			Mode:    0o640,
			Size:    int64(len(payload)),
			ModTime: time.Now().UTC(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(payload)
		return err
	}
	for _, item := range []struct {
		name string
		data []byte
	}{
		{"manifest.json", manBytes},
		{"config_bundle.json", cfgBytes},
		{"yijie.db", dbBytes},
	} {
		if err := writeEntry(item.name, item.data); err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, nil, err
		}
	}
	if err := tw.Close(); err != nil {
		_ = gw.Close()
		return nil, nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, nil, err
	}

	// Best-effort save into backups_dir for operator visibility.
	if bDir := s.cfg.BackupsDir(); bDir != "" {
		_ = os.MkdirAll(bDir, 0o750)
		dest := filepath.Join(bDir, "yijie-unified-"+time.Now().UTC().Format("20060102-150405")+".tar.gz")
		_ = os.WriteFile(dest, out.Bytes(), 0o600)
	}
	return out.Bytes(), &manifest, nil
}

// PreflightUnifiedBackup verifies archive safety, digests, schema version, DB integrity, and config bundle compatibility.
func (s *Service) PreflightUnifiedBackup(ctx context.Context, archiveBytes []byte, validateDirs bool) (*UnifiedPreflightReport, error) {
	rep := &UnifiedPreflightReport{}
	files, err := readUnifiedArchiveEntries(archiveBytes)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
		return rep, nil
	}
	manRaw, ok := files["manifest.json"]
	if !ok {
		rep.Errors = append(rep.Errors, "统一备份包缺少 manifest.json")
		return rep, nil
	}
	if err := json.Unmarshal(manRaw, &rep.Manifest); err != nil {
		rep.Errors = append(rep.Errors, "解析 manifest.json 失败: "+err.Error())
		return rep, nil
	}
	if rep.Manifest.Format != UnifiedFormatName {
		rep.Errors = append(rep.Errors, fmt.Sprintf("不支持的备份格式 %q", rep.Manifest.Format))
	}
	if rep.Manifest.FormatVersion != UnifiedFormatVersion {
		rep.Errors = append(rep.Errors, fmt.Sprintf("不支持的备份格式版本 %q", rep.Manifest.FormatVersion))
	}

	maxSchema, _ := db.MaxEmbeddedSchemaVersion()
	if maxSchema > 0 && rep.Manifest.SchemaVersion > maxSchema {
		rep.Errors = append(rep.Errors, fmt.Sprintf("备份数据库 schema v%d 高于当前核心支持上限 v%d，请先升级核心版本", rep.Manifest.SchemaVersion, maxSchema))
	} else if curSchema, sErr := db.CurrentSchemaVersion(ctx, s.db); sErr == nil && rep.Manifest.SchemaVersion < curSchema {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("备份 schema v%d 低于当前 v%d，停服替换恢复后重启核心将自动迁移", rep.Manifest.SchemaVersion, curSchema))
	}

	dbRaw, hasDB := files[rep.Manifest.DBFilename]
	cfgRaw, hasCfg := files[rep.Manifest.ConfigFilename]
	if !hasDB || !hasCfg {
		rep.Errors = append(rep.Errors, "统一备份包内容不完整（缺少数据库快照或配置包）")
		return rep, nil
	}
	if sum := sha256HexBytes(dbRaw); sum != rep.Manifest.DBSHA256 {
		rep.Errors = append(rep.Errors, "数据库快照 SHA-256 校验失败")
	}
	if sum := sha256HexBytes(cfgRaw); sum != rep.Manifest.ConfigSHA256 {
		rep.Errors = append(rep.Errors, "配置包 SHA-256 校验失败")
	}

	// Verify SQLite snapshot integrity offline in a temp file.
	tmpDir, tErr := os.MkdirTemp("", "yijie-unified-chk-*")
	if tErr != nil {
		return rep, tErr
	}
	defer os.RemoveAll(tmpDir)
	tmpDB := filepath.Join(tmpDir, "check.db")
	if wErr := os.WriteFile(tmpDB, dbRaw, 0o600); wErr != nil {
		return rep, wErr
	}
	if iErr := db.VerifyBackupIntegrity(ctx, tmpDB); iErr != nil {
		rep.Errors = append(rep.Errors, "数据库完整性校验失败: "+iErr.Error())
	} else {
		rep.DBIntegrityOK = true
	}

	var cfgBundle ConfigBundle
	if uErr := json.Unmarshal(cfgRaw, &cfgBundle); uErr != nil {
		rep.Errors = append(rep.Errors, "解析 config_bundle.json 失败: "+uErr.Error())
	} else {
		cp := s.Preflight(ctx, cfgBundle, validateDirs)
		rep.ConfigPreflight = cp
		rep.PendingCredentials = cfgBundle.PendingCredentials
		rep.Warnings = append(rep.Warnings, cp.Warnings...)
		rep.Errors = append(rep.Errors, cp.Errors...)
	}

	rep.Valid = len(rep.Errors) == 0 && rep.DBIntegrityOK
	return rep, nil
}

// RestoreUnifiedBackup verifies the archive, takes a pre-restore safety DB backup, applies sanitized config + refills,
// and stages the verified SQLite snapshot into backups_dir ready for stop-and-swap (DEC-07 / DEC-17 / D53).
func (s *Service) RestoreUnifiedBackup(ctx context.Context, archiveBytes []byte, opts ImportOptions) (*UnifiedRestoreReport, error) {
	pre, err := s.PreflightUnifiedBackup(ctx, archiveBytes, opts.ValidateDirs)
	if err != nil {
		return nil, err
	}
	if !pre.Valid {
		return nil, fmt.Errorf("统一备份包预检未通过: %s", strings.Join(pre.Errors, "; "))
	}

	files, err := readUnifiedArchiveEntries(archiveBytes)
	if err != nil {
		return nil, err
	}
	var cfgBundle ConfigBundle
	if err := json.Unmarshal(files[pre.Manifest.ConfigFilename], &cfgBundle); err != nil {
		return nil, err
	}

	// 1. Pre-restore safety snapshot before mutating anything.
	bDir := s.cfg.BackupsDir()
	_ = os.MkdirAll(bDir, 0o750)
	ts := time.Now().UTC().Format("20060102-150405")
	preRestorePath := filepath.Join(bDir, "pre-restore-"+ts+".db")
	escaped := strings.ReplaceAll(preRestorePath, "'", "''")
	if _, bErr := s.db.ExecContext(ctx, "VACUUM INTO '"+escaped+"'"); bErr != nil {
		return nil, fmt.Errorf("创建恢复前安全快照失败: %w", bErr)
	}

	// 2. Stage verified DB snapshot inside backups_dir.
	stagedDBPath := filepath.Join(bDir, "staged-restore-"+ts+".db")
	if err := os.WriteFile(stagedDBPath, files[pre.Manifest.DBFilename], 0o600); err != nil {
		return nil, fmt.Errorf("暂存数据库快照失败: %w", err)
	}
	if err := db.VerifyBackupIntegrity(ctx, stagedDBPath); err != nil {
		_ = os.Remove(stagedDBPath)
		return nil, err
	}

	// 3. Apply sanitized config + libraries/rules + credential refills cleanly.
	cfgRep, err := s.Import(ctx, cfgBundle, opts)
	if err != nil {
		return nil, err
	}

	// 4. Schedule staged DB snapshot to auto-apply on next startup.
	if err := db.SchedulePendingRestore(bDir, filepath.Base(stagedDBPath)); err != nil {
		return nil, err
	}

	return &UnifiedRestoreReport{
		PreRestoreBackupPath: preRestorePath,
		StagedDBPath:         stagedDBPath,
		TargetDBPath:         s.cfg.DBPath(),
		ConfigImport:         *cfgRep,
		RemainingPrompts:     cfgRep.RemainingPrompts,
		Message:              "统一备份包校验通过：完整配置与凭据已实时生效；历史 SQLite 快照已校验并标记为待恢复，下次重启 YiJie 时将自动原子替换数据库。",
	}, nil
}

func readUnifiedArchiveEntries(archiveBytes []byte) (map[string][]byte, error) {
	if int64(len(archiveBytes)) > maxUnifiedArchiveRaw {
		return nil, errors.New("备份包体积超过 256MB 上限")
	}
	gr, err := gzip.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return nil, fmt.Errorf("读取 gzip 备份包失败: %w", err)
	}
	defer gr.Close()

	tr := tar.NewReader(io.LimitReader(gr, maxUnifiedArchiveRaw))
	out := make(map[string][]byte)
	var total int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 tar 备份包失败: %w", err)
		}
		clean := filepath.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return nil, fmt.Errorf("备份包禁止包含符号链接或硬链接: %s", hdr.Name)
		}
		if clean == "." || strings.Contains(clean, "..") || strings.HasPrefix(clean, "/") || strings.Contains(clean, "/") {
			return nil, fmt.Errorf("备份包包含非法路径: %s", hdr.Name)
		}
		if _, exists := out[clean]; exists {
			return nil, fmt.Errorf("备份包存在重复条目: %s", clean)
		}
		if hdr.Size < 0 || total+hdr.Size > maxUnifiedArchiveRaw {
			return nil, errors.New("备份包解压体积超限")
		}
		data, rErr := io.ReadAll(io.LimitReader(tr, hdr.Size+1))
		if rErr != nil {
			return nil, rErr
		}
		if int64(len(data)) != hdr.Size {
			return nil, fmt.Errorf("备份条目 %s 长度不匹配", clean)
		}
		total += hdr.Size
		out[clean] = data
	}
	// Drain trailing tar padding so gzip.Reader validates the trailing CRC32 & ISIZE checksum.
	if _, dErr := io.Copy(io.Discard, io.LimitReader(gr, 1024*1024)); dErr != nil {
		return nil, fmt.Errorf("校验 gzip 归档尾部 CRC 失败: %w", dErr)
	}
	return out, nil
}

func sha256HexBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
