package core

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"database/sql"
	_ "modernc.org/sqlite"
)

// Backup & restore (v0.8.0).
//
// A backup is a zip containing:
//   manifest.json   app/version/schema/time/counts + warnings
//   youshu.db       consistent SQLite snapshot (VACUUM INTO)
//   attachments/…   cached attachment bytes (optional)
//
// Everything else (accounts, rules, contacts, settings, drafts,
// sent records, MCP token hashes) lives in the database. Mailbox
// auth codes stay in their encrypted form: the master key / master
// password is NOT part of the backup, so restoring onto a different
// data directory requires the original master.key (or the same
// YOUSHU_MASTER_PASSWORD) for auth codes to decrypt. The manifest
// and UI say so explicitly; treat the file as sensitive anyway —
// it contains all mail bodies.
//
// Restore is staged: the uploaded database is validated, the
// current data is auto-backed-up, and the new database is parked in
// restore-pending/. OpenStore swaps it in on next start, so a
// restore never fights a live database handle and the UI can tell
// the user to restart the service.

const backupManifestName = "manifest.json"
const backupDBName = "youshu.db"

// CurrentSchemaVersion is the schema this build migrates to.
const CurrentSchemaVersion = 9

// BackupManifest describes one backup zip.
type BackupManifest struct {
	App                 string         `json:"app"`  // always "youshu"
	Kind                string         `json:"kind"` // full | account-export
	Version             string         `json:"version"`
	SchemaVersion       int            `json:"schema_version"`
	CreatedAt           time.Time      `json:"created_at"`
	IncludesAttachments bool           `json:"includes_attachments"`
	Account             string         `json:"account,omitempty"` // account-export only
	Counts              map[string]int `json:"counts,omitempty"`
	Note                string         `json:"note"`
}

const backupNote = "备份包含全部邮件正文，请妥善保管。邮箱授权码在库中为加密形态，master.key/主密码不在备份内：恢复到新的数据目录时需保留原 master.key（或相同的 YOUSHU_MASTER_PASSWORD），否则授权码无法解密、需重新填写。"

func (s *Store) schemaVersion() int {
	v, _ := s.GetSetting("schema_version")
	n, _ := strconv.Atoi(v)
	return n
}

func (s *Store) backupCounts() map[string]int {
	counts := map[string]int{}
	for _, t := range []string{"accounts", "messages", "drafts", "sent_mails", "rules", "contacts", "saved_searches"} {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + t).Scan(&n); err == nil {
			counts[t] = n
		}
	}
	return counts
}

// snapshotDB writes a consistent copy of the database to dst via
// VACUUM INTO (safe while the service is running, WAL included).
func (s *Store) snapshotDB(dst string) error {
	os.Remove(dst)
	// VACUUM INTO takes a string literal; escape single quotes.
	esc := strings.ReplaceAll(dst, "'", "''")
	_, err := s.db.Exec(`VACUUM INTO '` + esc + `'`)
	return err
}

// CreateBackup streams a full backup zip to w.
func (s *Store) CreateBackup(w io.Writer, includeAttachments bool) (*BackupManifest, error) {
	tmp, err := os.CreateTemp(s.dataDir, "backup-snapshot-*.db")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)
	if err := s.snapshotDB(tmpPath); err != nil {
		return nil, fmt.Errorf("数据库快照失败: %w", err)
	}
	manifest := &BackupManifest{
		App: "youshu", Kind: "full", Version: Version,
		SchemaVersion: s.schemaVersion(), CreatedAt: time.Now(),
		IncludesAttachments: includeAttachments,
		Counts:              s.backupCounts(), Note: backupNote,
	}
	zw := zip.NewWriter(w)
	mb, _ := json.MarshalIndent(manifest, "", "  ")
	if err := zipWrite(zw, backupManifestName, mb); err != nil {
		return nil, err
	}
	dbBytes, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, err
	}
	if err := zipWrite(zw, backupDBName, dbBytes); err != nil {
		return nil, err
	}
	if includeAttachments {
		root := filepath.Join(s.dataDir, "attachments")
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return nil
			}
			data, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil // cache file vanished mid-backup: skip
			}
			return zipWrite(zw, "attachments/"+filepath.ToSlash(rel), data)
		})
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return manifest, nil
}

func zipWrite(zw *zip.Writer, name string, data []byte) error {
	fw, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = fw.Write(data)
	return err
}

// --- stored backups (dataDir/backups) ---

// BackupInfo is one stored backup file.
type BackupInfo struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

func (s *Store) backupsDir() string { return filepath.Join(s.dataDir, "backups") }

// BackupToFile creates a backup in dataDir/backups and returns its
// file name. prefix distinguishes manual/auto/pre-restore backups.
func (s *Store) BackupToFile(prefix string, includeAttachments bool) (string, *BackupManifest, error) {
	if err := os.MkdirAll(s.backupsDir(), 0o700); err != nil {
		return "", nil, err
	}
	name := fmt.Sprintf("%s-%s.zip", prefix, time.Now().Format("20060102-150405"))
	f, err := os.Create(filepath.Join(s.backupsDir(), name))
	if err != nil {
		return "", nil, err
	}
	manifest, err := s.CreateBackup(f, includeAttachments)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(filepath.Join(s.backupsDir(), name))
		return "", nil, err
	}
	return name, manifest, nil
}

func (s *Store) ListBackups() ([]BackupInfo, error) {
	entries, err := os.ReadDir(s.backupsDir())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []BackupInfo
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".zip") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			out = append(out, BackupInfo{Name: e.Name(), Size: fi.Size(), ModTime: fi.ModTime()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ModTime.After(out[j].ModTime) })
	return out, nil
}

// backupPath validates a stored-backup name (no path traversal).
func (s *Store) backupPath(name string) (string, error) {
	if name == "" || name != filepath.Base(name) || !strings.HasSuffix(name, ".zip") {
		return "", fmt.Errorf("备份文件名不合法")
	}
	return filepath.Join(s.backupsDir(), name), nil
}

func (s *Store) DeleteBackup(name string) error {
	p, err := s.backupPath(name)
	if err != nil {
		return err
	}
	return os.Remove(p)
}

// OpenBackup opens a stored backup for download.
func (s *Store) OpenBackup(name string) (*os.File, error) {
	p, err := s.backupPath(name)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}

// pruneBackups keeps the newest keep auto backups, deleting older
// ones. Manual/pre-restore backups are never pruned.
func (s *Store) pruneBackups(keep int) {
	if keep <= 0 {
		return
	}
	list, err := s.ListBackups()
	if err != nil {
		return
	}
	var autos []BackupInfo
	for _, b := range list {
		if strings.HasPrefix(b.Name, "auto-") {
			autos = append(autos, b)
		}
	}
	for i, b := range autos {
		if i >= keep {
			s.DeleteBackup(b.Name)
		}
	}
}

// --- scheduled auto backup ---

// BackupSchedule is the auto-backup configuration (settings table).
type BackupSchedule struct {
	Enabled            bool
	Interval           string // daily | weekly
	Keep               int
	IncludeAttachments bool
	LastAt             *time.Time
	LastError          string
}

func LoadBackupSchedule(s *Store) BackupSchedule {
	cfg := BackupSchedule{
		Enabled:            s.GetSettingDefault("backup_auto_enabled", "0") == "1",
		Interval:           s.GetSettingDefault("backup_auto_interval", "daily"),
		Keep:               7,
		IncludeAttachments: s.GetSettingDefault("backup_include_attachments", "0") == "1",
		LastError:          s.GetSettingDefault("backup_last_error", ""),
	}
	if cfg.Interval != "weekly" {
		cfg.Interval = "daily"
	}
	if n, err := strconv.Atoi(s.GetSettingDefault("backup_keep", "")); err == nil && n > 0 {
		cfg.Keep = n
	}
	if v, ok := s.GetSetting("backup_last_at"); ok {
		if ts, err := strconv.ParseInt(v, 10, 64); err == nil && ts > 0 {
			t := time.Unix(ts, 0)
			cfg.LastAt = &t
		}
	}
	return cfg
}

func SaveBackupSchedule(s *Store, cfg BackupSchedule) {
	set := func(k string, on bool) {
		if on {
			s.SetSetting(k, "1")
		} else {
			s.SetSetting(k, "0")
		}
	}
	set("backup_auto_enabled", cfg.Enabled)
	set("backup_include_attachments", cfg.IncludeAttachments)
	interval := cfg.Interval
	if interval != "weekly" {
		interval = "daily"
	}
	s.SetSetting("backup_auto_interval", interval)
	keep := cfg.Keep
	if keep <= 0 {
		keep = 7
	}
	if keep > 365 {
		keep = 365
	}
	s.SetSetting("backup_keep", strconv.Itoa(keep))
}

func (cfg BackupSchedule) due(now time.Time) bool {
	if !cfg.Enabled {
		return false
	}
	if cfg.LastAt == nil {
		return true
	}
	span := 24 * time.Hour
	if cfg.Interval == "weekly" {
		span = 7 * 24 * time.Hour
	}
	return now.Sub(*cfg.LastAt) >= span
}

// MaybeAutoBackup runs one scheduled backup when due. Exported for
// tests; the loop below calls it periodically.
func (svc *Service) MaybeAutoBackup(now time.Time) (bool, error) {
	cfg := LoadBackupSchedule(svc.Store)
	if !cfg.due(now) {
		return false, nil
	}
	_, _, err := svc.Store.BackupToFile("auto", cfg.IncludeAttachments)
	if err != nil {
		svc.Store.SetSetting("backup_last_error", err.Error())
		return true, err
	}
	svc.Store.SetSetting("backup_last_at", strconv.FormatInt(now.Unix(), 10))
	svc.Store.SetSetting("backup_last_error", "")
	svc.Store.pruneBackups(cfg.Keep)
	return true, nil
}

// RunBackupLoop checks the auto-backup schedule periodically.
func (svc *Service) RunBackupLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	// First check shortly after start (covers "due while offline").
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-ticker.C:
		}
		if ran, err := svc.MaybeAutoBackup(time.Now()); err != nil {
			log.Printf("youshu: auto backup failed: %v", err)
		} else if ran {
			log.Printf("youshu: auto backup done")
		}
	}
}

// --- restore (staged) ---

func pendingRestoreDir(dataDir string) string {
	return filepath.Join(dataDir, "restore-pending")
}

// PendingRestoreInfo describes a staged restore awaiting restart.
type PendingRestoreInfo struct {
	Manifest BackupManifest `json:"manifest"`
	StagedAt time.Time      `json:"staged_at"`
}

// PendingRestore returns the staged restore info, if any.
func (s *Store) PendingRestore() (*PendingRestoreInfo, bool) {
	b, err := os.ReadFile(filepath.Join(pendingRestoreDir(s.dataDir), "pending.json"))
	if err != nil {
		return nil, false
	}
	var info PendingRestoreInfo
	if json.Unmarshal(b, &info) != nil {
		return nil, false
	}
	return &info, true
}

// CancelPendingRestore drops a staged restore.
func (s *Store) CancelPendingRestore() error {
	return os.RemoveAll(pendingRestoreDir(s.dataDir))
}

// StageRestore validates an uploaded backup zip, auto-backs-up the
// current data, and stages the restore for next service start.
// Returns the manifest and the pre-restore backup file name.
func (s *Store) StageRestore(zipData []byte) (*BackupManifest, string, error) {
	zr, err := zip.NewReader(bytesReaderAt(zipData), int64(len(zipData)))
	if err != nil {
		return nil, "", fmt.Errorf("不是有效的 zip 备份包: %w", err)
	}
	var manifest *BackupManifest
	var dbData []byte
	attachments := map[string][]byte{}
	for _, f := range zr.File {
		name := path.Clean(f.Name)
		if strings.HasPrefix(name, "../") || name == ".." || path.IsAbs(name) {
			return nil, "", fmt.Errorf("备份包包含非法路径 %q", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, "", err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, "", err
		}
		switch {
		case name == backupManifestName:
			var m BackupManifest
			if err := json.Unmarshal(data, &m); err != nil {
				return nil, "", fmt.Errorf("manifest.json 解析失败: %w", err)
			}
			manifest = &m
		case name == backupDBName:
			dbData = data
		case strings.HasPrefix(name, "attachments/") && !strings.HasSuffix(name, "/"):
			attachments[strings.TrimPrefix(name, "attachments/")] = data
		}
	}
	if manifest == nil {
		return nil, "", fmt.Errorf("备份包缺少 manifest.json，不是邮枢备份")
	}
	if manifest.App != "youshu" || manifest.Kind != "full" {
		return nil, "", fmt.Errorf("不是邮枢完整备份（app=%q kind=%q）", manifest.App, manifest.Kind)
	}
	if manifest.SchemaVersion > CurrentSchemaVersion {
		return nil, "", fmt.Errorf("备份来自更新版本（schema v%d，当前支持到 v%d），请先升级邮枢再恢复",
			manifest.SchemaVersion, CurrentSchemaVersion)
	}
	if len(dbData) == 0 {
		return nil, "", fmt.Errorf("备份包缺少 youshu.db")
	}
	if err := validateBackupDB(dbData); err != nil {
		return nil, "", err
	}
	// Safety net first: snapshot current data before staging.
	preName, _, err := s.BackupToFile("pre-restore", true)
	if err != nil {
		return nil, "", fmt.Errorf("恢复前自动备份当前数据失败，已中止: %w", err)
	}
	dir := pendingRestoreDir(s.dataDir)
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(filepath.Join(dir, backupDBName), dbData, 0o600); err != nil {
		return nil, "", err
	}
	if manifest.IncludesAttachments {
		for rel, data := range attachments {
			dst := filepath.Join(dir, "attachments", filepath.FromSlash(rel))
			if !strings.HasPrefix(dst, filepath.Join(dir, "attachments")+string(os.PathSeparator)) {
				continue
			}
			os.MkdirAll(filepath.Dir(dst), 0o700)
			os.WriteFile(dst, data, 0o600)
		}
		// Marker: replace the attachment cache on apply.
		os.WriteFile(filepath.Join(dir, "attachments.included"), nil, 0o600)
	}
	info := PendingRestoreInfo{Manifest: *manifest, StagedAt: time.Now()}
	ib, _ := json.MarshalIndent(info, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "pending.json"), ib, 0o600); err != nil {
		return nil, "", err
	}
	return manifest, preName, nil
}

// validateBackupDB opens the candidate database read-only and runs
// an integrity check plus a schema sanity probe.
func validateBackupDB(dbData []byte) error {
	tmp, err := os.CreateTemp("", "youshu-restore-check-*.db")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(dbData); err != nil {
		tmp.Close()
		return err
	}
	tmp.Close()
	db, err := sql.Open("sqlite", "file:"+tmpPath+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var result string
	if err := db.QueryRow(`PRAGMA quick_check`).Scan(&result); err != nil {
		return fmt.Errorf("备份数据库校验失败: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("备份数据库完整性检查未通过: %s", result)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('accounts','messages','settings')`).Scan(&n); err != nil || n != 3 {
		return fmt.Errorf("备份数据库缺少邮枢核心表，不是有效的邮枢备份")
	}
	return nil
}

// applyPendingRestore swaps a staged restore into place. Called by
// OpenStore before the database is opened.
func applyPendingRestore(dataDir string) error {
	dir := pendingRestoreDir(dataDir)
	pendingDB := filepath.Join(dir, backupDBName)
	if _, err := os.Stat(filepath.Join(dir, "pending.json")); err != nil {
		return nil // nothing staged
	}
	if _, err := os.Stat(pendingDB); err != nil {
		return nil
	}
	dbPath := filepath.Join(dataDir, "youshu.db")
	// Keep the replaced database around once, just in case the
	// pre-restore zip is not enough.
	if _, err := os.Stat(dbPath); err == nil {
		os.Rename(dbPath, filepath.Join(dataDir, "youshu.db.before-restore"))
	}
	os.Remove(dbPath + "-wal")
	os.Remove(dbPath + "-shm")
	if err := os.Rename(pendingDB, dbPath); err != nil {
		// Cross-device fallback.
		data, rerr := os.ReadFile(pendingDB)
		if rerr != nil {
			return rerr
		}
		if werr := os.WriteFile(dbPath, data, 0o600); werr != nil {
			return werr
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "attachments.included")); err == nil {
		os.RemoveAll(filepath.Join(dataDir, "attachments"))
		src := filepath.Join(dir, "attachments")
		if _, err := os.Stat(src); err == nil {
			os.Rename(src, filepath.Join(dataDir, "attachments"))
		}
	}
	os.RemoveAll(dir)
	log.Printf("youshu: pending restore applied")
	return nil
}

type bytesReaderAtT struct{ b []byte }

func bytesReaderAt(b []byte) io.ReaderAt { return bytesReaderAtT{b} }
func (r bytesReaderAtT) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(r.b)) {
		return 0, io.EOF
	}
	n := copy(p, r.b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// --- per-account .eml export ---

// ExportFailure is one message that could not be exported as raw
// .eml (a locally reconstructed copy may have been written instead).
type ExportFailure struct {
	Folder  string `json:"folder"`
	UID     uint32 `json:"uid"`
	Subject string `json:"subject"`
	Error   string `json:"error"`
	// Reconstructed: a local copy was written from stored fields
	// (body/headers preserved, attachment bytes may be missing).
	Reconstructed bool `json:"reconstructed"`
}

// ExportResult summarizes an account export.
type ExportResult struct {
	Account   string          `json:"account"`
	Total     int             `json:"total"`
	Exported  int             `json:"exported"`
	Failures  []ExportFailure `json:"failures,omitempty"`
	FileName  string          `json:"file_name,omitempty"`
	StartedAt time.Time       `json:"started_at"`
	DoneAt    *time.Time      `json:"done_at,omitempty"`
}

// ExportJob is an async account export with progress.
type ExportJob struct {
	ID       string
	Running  bool
	Done     int
	Total    int
	Result   *ExportResult
	Err      string
	filePath string
}

var (
	exportMu   sync.Mutex
	exportJobs = map[string]*ExportJob{}
	exportSeq  int
)

// StartAccountExport launches an async export; poll with ExportJobByID.
func (svc *Service) StartAccountExport(accountID int64) (*ExportJob, error) {
	acct, err := svc.Store.GetAccount(accountID)
	if err != nil {
		return nil, err
	}
	exportMu.Lock()
	exportSeq++
	job := &ExportJob{ID: strconv.Itoa(exportSeq), Running: true}
	exportJobs[job.ID] = job
	exportMu.Unlock()
	go func() {
		res, path, err := svc.exportAccount(acct, func(done, total int) {
			exportMu.Lock()
			job.Done, job.Total = done, total
			exportMu.Unlock()
		})
		exportMu.Lock()
		job.Running = false
		job.Result = res
		job.filePath = path
		if err != nil {
			job.Err = err.Error()
		}
		exportMu.Unlock()
	}()
	return job, nil
}

func ExportJobByID(id string) (*ExportJob, bool) {
	exportMu.Lock()
	defer exportMu.Unlock()
	job, ok := exportJobs[id]
	if !ok {
		return nil, false
	}
	cp := *job
	return &cp, true
}

// OpenExportFile opens a finished export zip for download.
func (svc *Service) OpenExportFile(jobID string) (*os.File, string, error) {
	exportMu.Lock()
	job, ok := exportJobs[jobID]
	exportMu.Unlock()
	if !ok || job.Running || job.filePath == "" {
		return nil, "", fmt.Errorf("导出尚未完成")
	}
	f, err := os.Open(job.filePath)
	if err != nil {
		return nil, "", err
	}
	return f, filepath.Base(job.filePath), nil
}

type exportRow struct {
	id       int64
	folder   string
	uid      uint32
	subject  string
	date     int64
	pop3UIDL string
}

func (s *Store) accountExportRows(accountID int64) ([]exportRow, error) {
	rows, err := s.db.Query(`SELECT id,folder,uid,subject,date,pop3_uidl FROM messages
		WHERE account_id=? AND deleted=0 ORDER BY folder, date, uid`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []exportRow
	for rows.Next() {
		var r exportRow
		if err := rows.Scan(&r.id, &r.folder, &r.uid, &r.subject, &r.date, &r.pop3UIDL); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func exportFileName(r exportRow) string {
	subj := sanitizePath(r.subject)
	subj = strings.Map(func(c rune) rune {
		if c < 0x20 || strings.ContainsRune(`<>:"|?*`, c) {
			return '_'
		}
		return c
	}, subj)
	if runes := []rune(subj); len(runes) > 60 {
		subj = string(runes[:60])
	}
	if strings.TrimSpace(subj) == "" {
		subj = "no-subject"
	}
	return fmt.Sprintf("%s-%d-%s.eml", time.Unix(r.date, 0).Format("20060102-150405"), r.uid, subj)
}

// reconstructEML builds an .eml from locally stored fields when the
// raw original cannot be fetched. Marked as reconstructed.
func (svc *Service) reconstructEML(messageID int64) ([]byte, error) {
	m, err := svc.Store.GetMessage(messageID)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", m.From)
	fmt.Fprintf(&b, "To: %s\r\n", m.To)
	fmt.Fprintf(&b, "Subject: %s\r\n", m.Subject)
	fmt.Fprintf(&b, "Date: %s\r\n", m.Date.Format(time.RFC1123Z))
	if m.MessageID != "" {
		fmt.Fprintf(&b, "Message-ID: %s\r\n", m.MessageID)
	}
	b.WriteString("X-YouShu-Reconstructed: local copy, raw original unavailable, attachment bytes may be missing\r\n")
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n")
	b.WriteString(m.BodyText)
	return []byte(b.String()), nil
}

// exportAccount writes <dataDir>/exports/youshu-<email>-<ts>.zip with
// .eml files organized by folder. Raw originals are fetched from
// the server (IMAP batch FETCH / POP3 RETR), so attachment bytes
// are the originals; failures fall back to a reconstructed local
// copy and are listed in the result and in _export-report.txt.
func (svc *Service) exportAccount(acct *Account, progress func(done, total int)) (*ExportResult, string, error) {
	rows, err := svc.Store.accountExportRows(acct.ID)
	if err != nil {
		return nil, "", err
	}
	res := &ExportResult{Account: acct.Email, Total: len(rows), StartedAt: time.Now()}
	dir := filepath.Join(svc.Store.DataDir(), "exports")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	fileName := fmt.Sprintf("youshu-%s-%s.zip", sanitizePath(acct.Email), time.Now().Format("20060102-150405"))
	filePath := filepath.Join(dir, fileName)
	f, err := os.Create(filePath)
	if err != nil {
		return nil, "", err
	}
	zw := zip.NewWriter(f)
	folderLabel := map[string]string{}
	if folders, err := svc.Store.ListFolders(acct.ID); err == nil {
		for _, fo := range folders {
			folderLabel[fo.Name] = fo.Label()
		}
	}
	label := func(folder string) string {
		if l, ok := folderLabel[folder]; ok && l != "" {
			return sanitizePath(l)
		}
		return sanitizePath(DecodeMailboxName(folder))
	}

	// Group rows by folder, preserving order.
	var folderOrder []string
	byFolder := map[string][]exportRow{}
	for _, r := range rows {
		if _, ok := byFolder[r.folder]; !ok {
			folderOrder = append(folderOrder, r.folder)
		}
		byFolder[r.folder] = append(byFolder[r.folder], r)
	}

	done := 0
	writeOne := func(r exportRow, raw []byte, fetchErr error) {
		name := path.Join(sanitizePath(acct.Email), label(r.folder), exportFileName(r))
		if fetchErr == nil && len(raw) > 0 {
			if err := zipWrite(zw, name, raw); err == nil {
				res.Exported++
			} else {
				res.Failures = append(res.Failures, ExportFailure{r.folder, r.uid, r.subject, err.Error(), false})
			}
		} else {
			msg := "拉取原文失败"
			if fetchErr != nil {
				msg = fetchErr.Error()
			}
			if rec, rerr := svc.reconstructEML(r.id); rerr == nil {
				zipWrite(zw, name, rec)
				res.Exported++
				res.Failures = append(res.Failures, ExportFailure{r.folder, r.uid, r.subject, msg, true})
			} else {
				res.Failures = append(res.Failures, ExportFailure{r.folder, r.uid, r.subject, msg, false})
			}
		}
		done++
		if progress != nil {
			progress(done, res.Total)
		}
	}

	if acct.IsPOP3() {
		for _, folder := range folderOrder {
			for _, r := range byFolder[folder] {
				raw, err := svc.pop3RetrieveRaw(acct, r.pop3UIDL)
				writeOne(r, raw, err)
			}
		}
	} else {
		c, err := svc.connect(acct)
		if err != nil {
			// Whole account unreachable: reconstruct everything.
			for _, folder := range folderOrder {
				for _, r := range byFolder[folder] {
					writeOne(r, nil, err)
				}
			}
		} else {
			defer c.Close()
			for _, folder := range folderOrder {
				group := byFolder[folder]
				if _, err := c.Select(folder); err != nil {
					for _, r := range group {
						writeOne(r, nil, err)
					}
					continue
				}
				const batch = 20
				for i := 0; i < len(group); i += batch {
					end := i + batch
					if end > len(group) {
						end = len(group)
					}
					chunk := group[i:end]
					uids := make([]uint32, len(chunk))
					for j, r := range chunk {
						uids[j] = r.uid
					}
					fetched, ferr := c.UIDFetch(uids)
					byUID := map[uint32][]byte{}
					for _, fm := range fetched {
						byUID[fm.UID] = fm.Raw
					}
					for _, r := range chunk {
						raw, ok := byUID[r.uid]
						if ferr != nil {
							writeOne(r, nil, ferr)
						} else if !ok || len(raw) == 0 {
							writeOne(r, nil, fmt.Errorf("服务器未返回该邮件（可能已被其他客户端移动/删除）"))
						} else {
							writeOne(r, raw, nil)
						}
					}
				}
			}
		}
	}

	now := time.Now()
	res.DoneAt = &now
	res.FileName = fileName
	manifest := BackupManifest{
		App: "youshu", Kind: "account-export", Version: Version,
		SchemaVersion: svc.Store.schemaVersion(), CreatedAt: now,
		Account: acct.Email,
		Counts:  map[string]int{"total": res.Total, "exported": res.Exported, "failures": len(res.Failures)},
		Note:    ".eml 原文按文件夹组织，附件为服务器原件；失败清单见 _export-report.txt，标注 reconstructed 的为本地重建副本（附件字节可能缺失）。",
	}
	mb, _ := json.MarshalIndent(manifest, "", "  ")
	zipWrite(zw, backupManifestName, mb)
	var report strings.Builder
	fmt.Fprintf(&report, "账号 %s 导出报告\n共 %d 封，成功写入 %d 封，失败/重建 %d 封\n\n",
		acct.Email, res.Total, res.Exported, len(res.Failures))
	for _, fl := range res.Failures {
		kind := "失败"
		if fl.Reconstructed {
			kind = "已用本地内容重建"
		}
		fmt.Fprintf(&report, "[%s] 文件夹=%s UID=%d 主题=%s 原因=%s\n",
			kind, fl.Folder, fl.UID, fl.Subject, fl.Error)
	}
	zipWrite(zw, "_export-report.txt", []byte(report.String()))
	if err := zw.Close(); err != nil {
		f.Close()
		return res, "", err
	}
	if err := f.Close(); err != nil {
		return res, "", err
	}
	return res, filePath, nil
}
