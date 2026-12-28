package cfgpkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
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

	unifiedStagingDirName   = ".unified-staging"
	unifiedExportTmpDirName = ".unified-export-tmp"
	unifiedStagingRetention = 24 * time.Hour
)

// Package-level unified archive safety limits (initialized from db defaults; overridable in tests).
var (
	maxUnifiedTarEntries       = db.DefaultMaxUnifiedTarEntries
	maxUnifiedExtractedBytes   = db.DefaultMaxUnifiedExtractedBytes
	maxUnifiedGzipTrailerBytes = db.DefaultMaxUnifiedGzipTrailerBytes
	// maxUnifiedJSONEntryBytes bounds each non-.db (JSON/config) entry both during
	// streaming extraction and when read back into memory after extraction.
	maxUnifiedJSONEntryBytes int64 = 64 * 1024 * 1024
)

// UnifiedBackupManifest describes the contents and integrity digests of a unified backup bundle.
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

// UnifiedPreflightReport summarizes compatibility, checksum, SQLite integrity, and pending refills.
type UnifiedPreflightReport struct {
	Valid              bool                  `json:"valid"`
	Manifest           UnifiedBackupManifest `json:"manifest"`
	ConfigPreflight    PreflightReport       `json:"config_preflight"`
	PendingCredentials []CredentialPrompt    `json:"pending_credentials"`
	DBIntegrityOK      bool                  `json:"db_integrity_ok"`
	ArchiveSHA256      string                `json:"archive_sha256,omitempty"`
	PreflightToken     string                `json:"preflight_token,omitempty"`
	Warnings           []string              `json:"warnings,omitempty"`
	Errors             []string              `json:"errors,omitempty"`
}

// UnifiedRestoreReport summarizes the outcome of importing a unified backup bundle.
type UnifiedRestoreReport struct {
	PreRestoreBackupPath string             `json:"pre_restore_backup_path,omitempty"`
	StagedDBPath         string             `json:"staged_db_path"`
	TargetDBPath         string             `json:"target_db_path"`
	ConfigImport         ImportReport       `json:"config_import"`
	RemainingPrompts     []CredentialPrompt `json:"remaining_prompts,omitempty"`
	Message              string             `json:"message"`
}

type unifiedStagingReceipt struct {
	Token         string `json:"token"`
	ArchiveSHA256 string `json:"archive_sha256"`
	DBFilename    string `json:"db_filename"`
	DBSHA256      string `json:"db_sha256"`
	DBSizeBytes   int64  `json:"db_size_bytes"`
	IntegrityOK   bool   `json:"integrity_ok"`
	CreatedAt     string `json:"created_at"`
}

// WriteUnifiedBackup streams an online VACUUM INTO snapshot + sanitized config + SHA-256 manifest as
// tar.gz into dst without holding the database in memory. There is no 256MiB ceiling.
// The temporary SQLite snapshot is written inside a hidden directory under BackupsDir() rather than /tmp.
func (s *Service) WriteUnifiedBackup(ctx context.Context, dst io.Writer) (*UnifiedBackupManifest, error) {
	if s.db == nil || s.cfg == nil {
		return nil, errors.New("db/config service uninitialized")
	}
	exportTmpRoot := ""
	if bDir := strings.TrimSpace(s.cfg.BackupsDir()); bDir != "" {
		exportTmpRoot = filepath.Join(bDir, unifiedExportTmpDirName)
		if err := os.MkdirAll(exportTmpRoot, 0o700); err != nil {
			return nil, fmt.Errorf("create export temp dir failed: %w", err)
		}
		s.cleanupStaleUnifiedStaging(exportTmpRoot)
	}
	tmpDir, err := os.MkdirTemp(exportTmpRoot, "exp-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = os.RemoveAll(tmpDir)
		if exportTmpRoot != "" {
			_ = os.Remove(exportTmpRoot)
		}
	}()

	snapPath := filepath.Join(tmpDir, "yijie.db")
	escaped := strings.ReplaceAll(snapPath, "'", "''")
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO '"+escaped+"'"); err != nil {
		_ = os.Remove(snapPath)
		return nil, fmt.Errorf("create sqlite snapshot failed: %w", err)
	}
	_ = os.Chmod(snapPath, 0o600)
	if err := db.VerifyBackupIntegrity(ctx, snapPath); err != nil {
		return nil, err
	}
	dbSumHex, dbSize, err := db.FileSHA256Hex(snapPath)
	if err != nil {
		return nil, err
	}
	schemaVer, _ := db.CurrentSchemaVersion(ctx, s.db)

	bundle, err := s.Export(ctx)
	if err != nil {
		return nil, fmt.Errorf("export sanitized config bundle failed: %w", err)
	}
	cfgBytes, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return nil, err
	}
	cfgSum := sha256.Sum256(cfgBytes)
	manifest := UnifiedBackupManifest{
		Format:         UnifiedFormatName,
		FormatVersion:  UnifiedFormatVersion,
		AppName:        config.AppName,
		AppVersion:     config.AppVersion,
		SchemaVersion:  schemaVer,
		CreatedAtUTC:   time.Now().UTC().Format(time.RFC3339),
		DBFilename:     "yijie.db",
		DBSHA256:       dbSumHex,
		DBSizeBytes:    dbSize,
		ConfigFilename: "config_bundle.json",
		ConfigSHA256:   hex.EncodeToString(cfgSum[:]),
	}
	manBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}

	gw := gzip.NewWriter(dst)
	tw := tar.NewWriter(gw)
	writeBytes := func(name string, payload []byte) error {
		hdr := &tar.Header{Name: name, Mode: 0o640, Size: int64(len(payload)), ModTime: time.Now().UTC()}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(payload)
		return err
	}
	if err := writeBytes("manifest.json", manBytes); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := writeBytes("config_bundle.json", cfgBytes); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := tw.WriteHeader(&tar.Header{Name: "yijie.db", Mode: 0o640, Size: dbSize, ModTime: time.Now().UTC()}); err != nil {
		_ = gw.Close()
		return nil, err
	}
	dbFile, err := os.Open(snapPath)
	if err != nil {
		_ = gw.Close()
		return nil, err
	}
	_, cpErr := io.Copy(tw, dbFile)
	_ = dbFile.Close()
	if cpErr != nil {
		_ = gw.Close()
		return nil, cpErr
	}
	if err := tw.Close(); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return &manifest, nil
}

// ExportUnifiedBackup compatibility wrapper returning archive bytes (saves a managed .tar.gz into backups_dir).
// For large databases prefer WriteUnifiedBackup streaming straight to a file/HTTP response.
func (s *Service) ExportUnifiedBackup(ctx context.Context) ([]byte, *UnifiedBackupManifest, error) {
	var buf bytes.Buffer
	manifest, err := s.WriteUnifiedBackup(ctx, &buf)
	if err != nil {
		return nil, nil, err
	}
	data := buf.Bytes()
	if bDir := s.cfg.BackupsDir(); bDir != "" {
		s.saveUnifiedArchiveFile(data, manifest)
	}
	return data, manifest, nil
}

func (s *Service) saveUnifiedArchiveFile(data []byte, man *UnifiedBackupManifest) string {
	bDir := s.cfg.BackupsDir()
	if bDir == "" {
		return ""
	}
	if err := os.MkdirAll(bDir, 0o750); err != nil {
		return ""
	}
	name := fmt.Sprintf("yijie-unified-%s-%s.tar.gz", time.Now().UTC().Format("20060102-150405"), randomHexSuffix(4))
	dest := filepath.Join(bDir, name)
	if err := writePrivateFileAtomic(dest, data); err != nil {
		return ""
	}
	_, _ = db.PruneUnifiedBackups(bDir, db.DefaultUnifiedBackupRetention)
	return dest
}

// PreflightUnifiedBackup verifies an in-memory archive (legacy compatibility API) using disk-backed extraction.
func (s *Service) PreflightUnifiedBackup(ctx context.Context, archiveBytes []byte, validateDirs bool) (*UnifiedPreflightReport, error) {
	rep, token, err := s.preflightUnifiedFromReader(ctx, bytes.NewReader(archiveBytes), int64(len(archiveBytes)), "", validateDirs)
	if err != nil {
		return rep, err
	}
	if token != "" {
		// Legacy bytes API does not hand out a restore token: remove staging copy immediately after preflight.
		_ = os.RemoveAll(filepath.Join(s.cfg.BackupsDir(), unifiedStagingDirName, token))
	}
	return rep, nil
}

// PreflightUnifiedBackupFile streams an uploaded archive file into persistent staging on backups_dir,
// verifies digests and runs PRAGMA integrity_check once, returning a token bound to the staged DB SHA-256.
func (s *Service) PreflightUnifiedBackupFile(ctx context.Context, archivePath string, expectedArchiveSHA string, validateDirs bool) (*UnifiedPreflightReport, string, error) {
	bDir := s.cfg.BackupsDir()
	stagingRoot := filepath.Join(bDir, unifiedStagingDirName)
	if err := os.MkdirAll(stagingRoot, 0o700); err != nil {
		return nil, "", err
	}
	s.cleanupStaleUnifiedStaging(stagingRoot)

	archiveSHA, _, hErr := db.FileSHA256Hex(archivePath)
	if hErr != nil {
		return nil, "", hErr
	}
	rep := &UnifiedPreflightReport{ArchiveSHA256: archiveSHA}
	if expectedArchiveSHA != "" && !strings.EqualFold(strings.TrimSpace(expectedArchiveSHA), archiveSHA) {
		rep.Errors = append(rep.Errors, "上传备份包 SHA-256 与声明值不一致")
		return rep, "", nil
	}

	token := randomHexSuffix(16)
	stagingDir := filepath.Join(stagingRoot, token)
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return nil, "", err
	}
	f, err := os.Open(archivePath)
	if err != nil {
		_ = os.RemoveAll(stagingDir)
		return nil, "", err
	}
	meta, exErr := extractUnifiedArchiveToDir(f, stagingDir)
	_ = f.Close()
	if exErr != nil {
		_ = os.RemoveAll(stagingDir)
		rep.Errors = append(rep.Errors, exErr.Error())
		return rep, "", nil
	}
	if ok := s.evaluatePreflightFromDir(ctx, rep, stagingDir, meta, validateDirs, true); !ok {
		_ = os.RemoveAll(stagingDir)
		return rep, "", nil
	}
	receipt := unifiedStagingReceipt{
		Token:         token,
		ArchiveSHA256: archiveSHA,
		DBFilename:    rep.Manifest.DBFilename,
		DBSHA256:      rep.Manifest.DBSHA256,
		DBSizeBytes:   rep.Manifest.DBSizeBytes,
		IntegrityOK:   true,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
	}
	if err := writeReceiptJSON(filepath.Join(stagingDir, "receipt.json"), receipt); err != nil {
		_ = os.RemoveAll(stagingDir)
		return nil, "", err
	}
	rep.PreflightToken = token
	return rep, token, nil
}

func (s *Service) preflightUnifiedFromReader(ctx context.Context, r io.Reader, _ int64, expectedArchiveSHA string, validateDirs bool) (*UnifiedPreflightReport, string, error) {
	rep := &UnifiedPreflightReport{}
	bDir := s.cfg.BackupsDir()
	stagingRoot := filepath.Join(bDir, unifiedStagingDirName)
	if err := os.MkdirAll(stagingRoot, 0o700); err != nil {
		return rep, "", err
	}
	s.cleanupStaleUnifiedStaging(stagingRoot)

	token := randomHexSuffix(16)
	stagingDir := filepath.Join(stagingRoot, token)
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return rep, "", err
	}

	// Compute compressed archive SHA-256 by streaming once to a temp upload file inside stagingDir (no RAM retention).
	tmpArchive := filepath.Join(stagingDir, ".upload.tar.gz")
	h := sha256.New()
	fOut, cErr := os.OpenFile(tmpArchive, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if cErr != nil {
		_ = os.RemoveAll(stagingDir)
		return rep, "", cErr
	}
	maxRaw := maxUnifiedExtractedBytes
	nRaw, cpErr := io.Copy(io.MultiWriter(fOut, h), io.LimitReader(r, maxRaw+1))
	_ = fOut.Close()
	if cpErr != nil {
		_ = os.RemoveAll(stagingDir)
		rep.Errors = append(rep.Errors, "保存上传备份失败: "+cpErr.Error())
		return rep, "", nil
	}
	if nRaw > maxRaw {
		_ = os.RemoveAll(stagingDir)
		rep.Errors = append(rep.Errors, fmt.Sprintf("备份包大小超过上限 (%d 字节)", maxRaw))
		return rep, "", nil
	}
	archiveSHA := hex.EncodeToString(h.Sum(nil))
	if expectedArchiveSHA != "" && !strings.EqualFold(strings.TrimSpace(expectedArchiveSHA), archiveSHA) {
		_ = os.RemoveAll(stagingDir)
		rep.Errors = append(rep.Errors, "上传备份包 SHA-256 与声明值不一致")
		return rep, "", nil
	}
	rep.ArchiveSHA256 = archiveSHA

	archF, oErr := os.Open(tmpArchive)
	if oErr != nil {
		_ = os.RemoveAll(stagingDir)
		return rep, "", oErr
	}
	meta, exErr := extractUnifiedArchiveToDir(archF, stagingDir)
	_ = archF.Close()
	_ = os.Remove(tmpArchive)
	if exErr != nil {
		_ = os.RemoveAll(stagingDir)
		rep.Errors = append(rep.Errors, exErr.Error())
		return rep, "", nil
	}

	if ok := s.evaluatePreflightFromDir(ctx, rep, stagingDir, meta, validateDirs, true); !ok {
		_ = os.RemoveAll(stagingDir)
		return rep, "", nil
	}

	receipt := unifiedStagingReceipt{
		Token:         token,
		ArchiveSHA256: archiveSHA,
		DBFilename:    rep.Manifest.DBFilename,
		DBSHA256:      rep.Manifest.DBSHA256,
		DBSizeBytes:   rep.Manifest.DBSizeBytes,
		IntegrityOK:   true,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
	}
	if err := writeReceiptJSON(filepath.Join(stagingDir, "receipt.json"), receipt); err != nil {
		_ = os.RemoveAll(stagingDir)
		return rep, "", err
	}
	rep.PreflightToken = token
	return rep, token, nil
}

func (s *Service) evaluatePreflightFromDir(ctx context.Context, rep *UnifiedPreflightReport, stagingDir string, meta map[string]entryDigest, validateDirs bool, runIntegrityCheck bool) bool {
	manPath := filepath.Join(stagingDir, "manifest.json")
	manRaw, rErr := readSmallFileBounded(manPath)
	if rErr != nil {
		rep.Errors = append(rep.Errors, "统一备份包缺少 manifest.json")
		return false
	}
	if err := json.Unmarshal(manRaw, &rep.Manifest); err != nil {
		rep.Errors = append(rep.Errors, "解析 manifest.json 失败: "+err.Error())
		return false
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

	if !isFlatSafeName(rep.Manifest.DBFilename) || !isFlatSafeName(rep.Manifest.ConfigFilename) {
		rep.Errors = append(rep.Errors, "manifest 声明的备份文件名非法")
		return false
	}
	dbMeta, hasDB := meta[rep.Manifest.DBFilename]
	cfgMeta, hasCfg := meta[rep.Manifest.ConfigFilename]
	if !hasDB || !hasCfg {
		rep.Errors = append(rep.Errors, "统一备份包内容不完整（缺少数据库快照或配置包）")
		return false
	}
	if !strings.EqualFold(dbMeta.sha256, rep.Manifest.DBSHA256) || dbMeta.size != rep.Manifest.DBSizeBytes {
		rep.Errors = append(rep.Errors, "数据库快照 SHA-256 校验失败")
	}
	if !strings.EqualFold(cfgMeta.sha256, rep.Manifest.ConfigSHA256) {
		rep.Errors = append(rep.Errors, "配置包 SHA-256 校验失败")
	}

	if runIntegrityCheck && !strings.EqualFold(dbMeta.sha256, rep.Manifest.DBSHA256) {
		rep.DBIntegrityOK = false
	} else if runIntegrityCheck {
		if iErr := db.VerifyBackupIntegrity(ctx, filepath.Join(stagingDir, rep.Manifest.DBFilename)); iErr != nil {
			rep.Errors = append(rep.Errors, "数据库完整性校验失败: "+iErr.Error())
		} else {
			rep.DBIntegrityOK = true
		}
	}

	cfgRaw, cfgErr := readSmallFileBounded(filepath.Join(stagingDir, rep.Manifest.ConfigFilename))
	if cfgErr != nil {
		rep.Errors = append(rep.Errors, "读取 config_bundle.json 失败")
		return false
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
	return rep.Valid
}

// RestoreUnifiedBackup streams a unified archive from memory and stages it for restart swap without online Import.
func (s *Service) RestoreUnifiedBackup(ctx context.Context, archiveBytes []byte, opts ImportOptions) (*UnifiedRestoreReport, error) {
	return s.RestoreUnifiedBackupFromReader(ctx, bytes.NewReader(archiveBytes), opts)
}

// RestoreUnifiedBackupFromReader streams an archive from r into preflight staging then stages for restart.
func (s *Service) RestoreUnifiedBackupFromReader(ctx context.Context, r io.Reader, opts ImportOptions) (*UnifiedRestoreReport, error) {
	pre, token, err := s.preflightUnifiedFromReader(ctx, r, 0, opts.ArchiveSHA256, opts.ValidateDirs)
	if err != nil {
		return nil, err
	}
	if !pre.Valid || token == "" {
		return nil, fmt.Errorf("统一备份包预检未通过: %s", strings.Join(pre.Errors, "; "))
	}
	return s.RestoreUnifiedBackupFromStaged(ctx, token, opts)
}

// RestoreUnifiedBackupFromStaged consumes a prior preflight token. Because preflight already bound
// PRAGMA integrity_check to the staged DB's SHA-256, restore verifies SHA-256 only (no repeated full
// integrity_check), does NOT run online s.Import, and schedules atomic DB swap on next restart.
func (s *Service) RestoreUnifiedBackupFromStaged(ctx context.Context, token string, opts ImportOptions) (*UnifiedRestoreReport, error) {
	if token == "" || filepath.Base(token) != token || strings.ContainsAny(token, "/\\. ") {
		return nil, errors.New("无效的预检凭据 token")
	}
	bDir := s.cfg.BackupsDir()
	stagingDir := filepath.Join(bDir, unifiedStagingDirName, token)
	receiptRaw, err := os.ReadFile(filepath.Join(stagingDir, "receipt.json"))
	if err != nil {
		return nil, errors.New("预检凭据已失效或不存在，请重新上传并预检备份")
	}
	var receipt unifiedStagingReceipt
	if err := json.Unmarshal(receiptRaw, &receipt); err != nil || !receipt.IntegrityOK || receipt.Token != token {
		return nil, errors.New("预检回执无效，请重新预检备份")
	}
	if opts.ArchiveSHA256 != "" && !strings.EqualFold(strings.TrimSpace(opts.ArchiveSHA256), receipt.ArchiveSHA256) {
		return nil, errors.New("备份包 SHA-256 与预检 token 绑定的归档不一致，请重新预检")
	}

	stagedInDir := filepath.Join(stagingDir, receipt.DBFilename)
	curSHA, curSize, hErr := db.FileSHA256Hex(stagedInDir)
	if hErr != nil || curSize != receipt.DBSizeBytes || !strings.EqualFold(curSHA, receipt.DBSHA256) {
		return nil, errors.New("暂存数据库快照与预检时的 SHA-256 不一致（文件已被变更），拒绝恢复，请重新预检")
	}

	cfgRaw, cfgErr := readSmallFileBounded(filepath.Join(stagingDir, "config_bundle.json"))
	if cfgErr != nil {
		// Fallback to manifest ConfigFilename if non-default.
		receiptDir := stagingDir
		mRaw, _ := os.ReadFile(filepath.Join(receiptDir, "manifest.json"))
		var m UnifiedBackupManifest
		_ = json.Unmarshal(mRaw, &m)
		if isFlatSafeName(m.ConfigFilename) {
			cfgRaw, cfgErr = readSmallFileBounded(filepath.Join(stagingDir, m.ConfigFilename))
		}
	}
	if cfgErr != nil {
		return nil, errors.New("暂存配置包缺失")
	}
	var cfgBundle ConfigBundle
	if err := json.Unmarshal(cfgRaw, &cfgBundle); err != nil {
		return nil, err
	}

	// 1. Pre-restore safety snapshot of live DB before scheduling swap (live DB is NOT mutated).
	// Write via hidden .tmp -> chmod -> atomic rename so failures never leave partial .db files.
	if err := os.MkdirAll(bDir, 0o750); err != nil {
		return nil, fmt.Errorf("创建备份目录失败: %w", err)
	}
	preRestorePath := uniqueBackupDirPath(bDir, "pre-restore-")
	preRestoreTmp := filepath.Join(bDir, "."+filepath.Base(preRestorePath)+".tmp")
	_ = os.Remove(preRestoreTmp)
	escaped := strings.ReplaceAll(preRestoreTmp, "'", "''")
	if _, bErr := s.db.ExecContext(ctx, "VACUUM INTO '"+escaped+"'"); bErr != nil {
		_ = os.Remove(preRestoreTmp)
		return nil, fmt.Errorf("创建恢复前安全快照失败: %w", bErr)
	}
	_ = os.Chmod(preRestoreTmp, 0o600)
	if err := os.Rename(preRestoreTmp, preRestorePath); err != nil {
		_ = os.Remove(preRestoreTmp)
		return nil, fmt.Errorf("提交恢复前安全快照失败: %w", err)
	}

	// Roll back all newly created artifacts (especially plaintext .opts.json sidecar) if any later step fails.
	var stagedDBPath, bp, op string
	committed := false
	defer func() {
		if committed {
			return
		}
		if op != "" {
			_ = os.Remove(op)
		}
		if bp != "" {
			_ = os.Remove(bp)
		}
		if stagedDBPath != "" {
			_ = os.Remove(stagedDBPath)
		}
		_ = os.Remove(preRestorePath)
	}()

	// 2. Move verified DB snapshot atomically into backups_dir for restart swap (same filesystem).
	ts := strings.TrimSuffix(filepath.Base(preRestorePath), ".db")
	ts = strings.TrimPrefix(ts, "pre-restore-")
	stagedDBPath = filepath.Join(bDir, "staged-restore-"+ts+".db")
	if err := moveFileAtomicOrCopy(stagedInDir, stagedDBPath); err != nil {
		stagedDBPath = ""
		return nil, fmt.Errorf("暂存数据库快照失败: %w", err)
	}

	// 3. Persist deferred bundle + refill options sidecars (0600, deleted after post-restart apply).
	// Online s.Import is intentionally NOT called: nothing overwrites live DB or config.json before restart.
	base := strings.TrimSuffix(filepath.Base(stagedDBPath), ".db")
	bp, op = db.PostRestoreSidecarPaths(bDir, base)
	if err := writePrivateFileAtomic(bp, cfgRaw); err != nil {
		return nil, err
	}
	optsRaw, mErr := json.Marshal(ImportOptions{ValidateDirs: opts.ValidateDirs, Refills: opts.Refills})
	if mErr != nil {
		return nil, mErr
	}
	if err := writePrivateFileAtomic(op, optsRaw); err != nil {
		return nil, err
	}

	// 4. Schedule restart swap bound to SHA-256 (skip redundant PRAGMA integrity_check).
	if err := db.SchedulePendingRestoreWithDigest(bDir, filepath.Base(stagedDBPath), receipt.DBSHA256, true); err != nil {
		return nil, err
	}
	committed = true
	_ = os.RemoveAll(stagingDir)

	remaining := make([]CredentialPrompt, 0, len(cfgBundle.PendingCredentials))
	for _, pr := range cfgBundle.PendingCredentials {
		if strings.TrimSpace(opts.Refills[pr.Key]) == "" {
			remaining = append(remaining, pr)
		}
	}
	return &UnifiedRestoreReport{
		PreRestoreBackupPath: preRestorePath,
		StagedDBPath:         stagedDBPath,
		TargetDBPath:         s.cfg.DBPath(),
		ConfigImport: ImportReport{
			Applied:          false,
			RemainingPrompts: remaining,
		},
		RemainingPrompts: remaining,
		Message:          "统一备份包校验与 SHA-256 绑定通过：已生成恢复前安全快照并暂存数据库。当前运行的配置与数据库未被在线修改；请重启 yijie，重启时将自动原子替换数据库并一次性应用备份配置与已补填凭据。",
	}, nil
}

// ApplyPendingPostRestore applies deferred config bundle + credential refills exactly once AFTER a
// restart has atomically swapped the DB snapshot in. It is a no-op when no pending post-restore marker exists.
func (s *Service) ApplyPendingPostRestore(ctx context.Context) (*ImportReport, error) {
	if s.cfg == nil || s.db == nil {
		return nil, errors.New("cfgpkg service uninitialized")
	}
	bDir := s.cfg.BackupsDir()
	base, err := db.PendingPostRestoreBase(bDir)
	if err != nil || base == "" {
		return nil, err
	}
	bp, op := db.PostRestoreSidecarPaths(bDir, base)
	bRaw, bErr := readSmallFileBounded(bp)
	oRaw, oErr := os.ReadFile(op)
	if bErr != nil || oErr != nil {
		return nil, errors.New("延后恢复配置或参数 sidecar 缺失")
	}
	var bundle ConfigBundle
	var opts ImportOptions
	if err := json.Unmarshal(bRaw, &bundle); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(oRaw, &opts); err != nil {
		return nil, err
	}
	rep, err := s.Import(ctx, bundle, opts)
	if err != nil {
		// Keep sidecars for retry on next restart (or admin cleanup); do not half-clear.
		return rep, err
	}
	db.ClearPendingPostRestore(bDir, base)
	return rep, nil
}

func (s *Service) cleanupStaleUnifiedStaging(stagingRoot string) {
	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-unifiedStagingRetention)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, iErr := e.Info()
		if iErr != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(stagingRoot, e.Name()))
	}
}

type entryDigest struct {
	sha256 string
	size   int64
}

// extractUnifiedArchiveToDir streams tar.gz entries straight to disk inside destDir (no 256MiB limit,
// no full-archive RAM buffering) while enforcing zip/gzip bomb bounds (entry count, cumulative disk bytes,
// and trailing gzip drain bytes), returning per-entry SHA-256 and byte size computed during the write.
func extractUnifiedArchiveToDir(r io.Reader, destDir string) (map[string]entryDigest, error) {
	gr, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("读取 gzip 备份包失败: %w", err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	out := make(map[string]entryDigest)
	buf := make([]byte, 256*1024)
	entryCount := 0
	var totalBytes int64
	maxEntries := maxUnifiedTarEntries
	maxTotalBytes := maxUnifiedExtractedBytes
	maxTrailerBytes := maxUnifiedGzipTrailerBytes

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 tar 备份包失败: %w", err)
		}
		entryCount++
		if entryCount > maxEntries {
			return nil, fmt.Errorf("备份包条目数量超过上限 (%d)，疑似归档炸弹", maxEntries)
		}
		clean := filepath.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return nil, fmt.Errorf("备份包禁止包含非普通文件或链接: %s", hdr.Name)
		}
		if !isFlatSafeName(clean) {
			return nil, fmt.Errorf("备份包包含非法路径: %s", hdr.Name)
		}
		if _, exists := out[clean]; exists {
			return nil, fmt.Errorf("备份包存在重复条目: %s", clean)
		}
		if hdr.Size < 0 {
			return nil, fmt.Errorf("备份条目 %s 长度非法", clean)
		}
		remaining := maxTotalBytes - totalBytes
		isDBEntry := strings.HasSuffix(strings.ToLower(clean), ".db")
		entryLimit := remaining
		perEntryCap := false
		if !isDBEntry && entryLimit > maxUnifiedJSONEntryBytes {
			entryLimit = maxUnifiedJSONEntryBytes
			perEntryCap = true
		}
		if hdr.Size > entryLimit {
			if perEntryCap {
				return nil, fmt.Errorf("备份条目 %s 超过单条大小上限 (%d 字节)，疑似归档炸弹", clean, maxUnifiedJSONEntryBytes)
			}
			return nil, fmt.Errorf("备份包解压总大小超过上限 (%d 字节)，疑似归档炸弹", maxTotalBytes)
		}
		outPath := filepath.Join(destDir, clean)
		f, oErr := os.OpenFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if oErr != nil {
			return nil, fmt.Errorf("创建暂存条目失败: %w", oErr)
		}
		h := sha256.New()
		n, cpErr := io.CopyBuffer(io.MultiWriter(f, h), io.LimitReader(tr, entryLimit+1), buf)
		cErr := f.Close()
		if cpErr != nil {
			_ = os.Remove(outPath)
			return nil, fmt.Errorf("写入备份条目 %s 失败: %w", clean, cpErr)
		}
		if cErr != nil {
			_ = os.Remove(outPath)
			return nil, fmt.Errorf("关闭备份条目 %s 失败: %w", clean, cErr)
		}
		if n > entryLimit {
			_ = os.Remove(outPath)
			if perEntryCap {
				return nil, fmt.Errorf("备份条目 %s 超过单条大小上限 (%d 字节)，疑似归档炸弹", clean, maxUnifiedJSONEntryBytes)
			}
			return nil, fmt.Errorf("备份包解压总大小超过上限 (%d 字节)，疑似归档炸弹", maxTotalBytes)
		}
		if n != hdr.Size {
			_ = os.Remove(outPath)
			return nil, fmt.Errorf("备份条目 %s 长度不匹配", clean)
		}
		totalBytes += n
		out[clean] = entryDigest{sha256: hex.EncodeToString(h.Sum(nil)), size: n}
	}
	// Drain bounded trailing tar padding so gzip.Reader validates trailing CRC32 & ISIZE checksum
	// without allowing an unbounded post-tar gzip bomb to burn CPU.
	drained, dErr := io.CopyBuffer(io.Discard, io.LimitReader(gr, maxTrailerBytes+1), buf)
	if dErr != nil {
		return nil, fmt.Errorf("校验 gzip 归档尾部 CRC 失败: %w", dErr)
	}
	if drained > maxTrailerBytes {
		return nil, fmt.Errorf("备份包尾部冗余数据超过上限 (%d 字节)，疑似 gzip 炸弹", maxTrailerBytes)
	}
	return out, nil
}

func isFlatSafeName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if filepath.Base(name) != name || strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") {
		return false
	}
	return true
}

func readSmallFileBounded(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > maxUnifiedJSONEntryBytes {
		return nil, errors.New("备份元数据文件过大")
	}
	return io.ReadAll(io.LimitReader(f, maxUnifiedJSONEntryBytes))
}

func writeReceiptJSON(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writePrivateFileAtomic(path, raw)
}

func writePrivateFileAtomic(path string, data []byte) error {
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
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
	return nil
}

func randomHexSuffix(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func uniqueBackupDirPath(bDir, prefix string) string {
	for i := 0; i < 10; i++ {
		name := fmt.Sprintf("%s%s-%s.db", prefix, time.Now().UTC().Format("20060102-150405"), randomHexSuffix(3))
		p := filepath.Join(bDir, name)
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
	}
	return filepath.Join(bDir, fmt.Sprintf("%s%d.db", prefix, time.Now().UnixNano()))
}

func moveFileAtomicOrCopy(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	_ = out.Sync()
	cErr := out.Close()
	if cpErr != nil || cErr != nil {
		_ = os.Remove(dst)
		if cpErr != nil {
			return cpErr
		}
		return cErr
	}
	return nil
}
