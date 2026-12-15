package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/youshu/youshu/core"
)

// --- 备份与恢复 ---

type backupRow struct {
	core.BackupInfo
	SizeLabel string
}

func (h *Handler) settingsBackup(w http.ResponseWriter, r *http.Request) {
	data := h.settingsData("backup")
	flash(data, r)
	backups, _ := h.svc.Store.ListBackups()
	rows := make([]backupRow, 0, len(backups))
	for _, b := range backups {
		rows = append(rows, backupRow{b, humanBytes(b.Size)})
	}
	data["BackupRows"] = rows
	data["Schedule"] = core.LoadBackupSchedule(h.svc.Store)
	if pending, ok := h.svc.Store.PendingRestore(); ok {
		data["Pending"] = pending
	}
	if id := r.URL.Query().Get("export"); id != "" {
		if job, ok := core.ExportJobByID(id); ok {
			data["ExportJob"] = job
		}
	}
	h.render(w, "settings_backup", data)
}

// createBackup makes a manual backup; by default it also downloads
// the zip, store_only=1 just keeps it on the server.
func (h *Handler) createBackup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	includeAtt := r.FormValue("include_attachments") == "1"
	name, _, err := h.svc.Store.BackupToFile("manual", includeAtt)
	if err != nil {
		http.Redirect(w, r, "/settings/backup?err="+url.QueryEscape("备份失败："+err.Error()), http.StatusSeeOther)
		return
	}
	if r.FormValue("store_only") == "1" {
		http.Redirect(w, r, "/settings/backup?ok="+url.QueryEscape("备份已保存到服务器："+name), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/backup/download?name="+url.QueryEscape(name), http.StatusSeeOther)
}

func (h *Handler) downloadBackup(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	f, err := h.svc.Store.OpenBackup(name)
	if err != nil {
		http.Error(w, "备份文件不存在", 404)
		return
	}
	defer f.Close()
	fi, _ := f.Stat()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
	if fi != nil {
		w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	}
	io.Copy(w, f)
}

func (h *Handler) deleteBackup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if err := h.svc.Store.DeleteBackup(r.FormValue("name")); err != nil {
		http.Redirect(w, r, "/settings/backup?err="+url.QueryEscape("删除失败："+err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/backup?ok=备份已删除", http.StatusSeeOther)
}

func (h *Handler) saveBackupSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	keep, _ := strconv.Atoi(r.FormValue("keep"))
	core.SaveBackupSchedule(h.svc.Store, core.BackupSchedule{
		Enabled:            r.FormValue("enabled") == "1",
		Interval:           r.FormValue("interval"),
		Keep:               keep,
		IncludeAttachments: r.FormValue("include_attachments") == "1",
	})
	http.Redirect(w, r, "/settings/backup?ok=定时备份设置已保存", http.StatusSeeOther)
}

// restoreBackup stages an uploaded backup; it takes effect on the
// next service restart (current data is auto-backed-up first).
func (h *Handler) restoreBackup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	// Backups can be large (mail bodies + attachment cache).
	r.Body = http.MaxBytesReader(w, r.Body, 2<<30)
	file, _, err := r.FormFile("backup")
	if err != nil {
		http.Redirect(w, r, "/settings/backup?err="+url.QueryEscape("请选择备份 zip 文件"), http.StatusSeeOther)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		http.Redirect(w, r, "/settings/backup?err="+url.QueryEscape("读取上传文件失败："+err.Error()), http.StatusSeeOther)
		return
	}
	manifest, preName, err := h.svc.Store.StageRestore(data)
	if err != nil {
		http.Redirect(w, r, "/settings/backup?err="+url.QueryEscape("恢复校验失败："+err.Error()), http.StatusSeeOther)
		return
	}
	msg := fmt.Sprintf("备份已校验并暂存（v%s，备份于 %s）。当前数据已自动备份为 %s。重启邮枢服务后恢复生效。",
		manifest.Version, manifest.CreatedAt.Format("2006-01-02 15:04"), preName)
	http.Redirect(w, r, "/settings/backup?ok="+url.QueryEscape(msg), http.StatusSeeOther)
}

func (h *Handler) cancelRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	h.svc.Store.CancelPendingRestore()
	http.Redirect(w, r, "/settings/backup?ok=已取消待恢复，当前数据保持不变", http.StatusSeeOther)
}

// --- 单账号 .eml 导出 ---

func (h *Handler) startExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	accountID, _ := strconv.ParseInt(r.FormValue("account_id"), 10, 64)
	job, err := h.svc.StartAccountExport(accountID)
	if err != nil {
		http.Redirect(w, r, "/settings/backup?err="+url.QueryEscape("导出启动失败："+err.Error())+"#export", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/backup?export="+job.ID+"#export", http.StatusSeeOther)
}

func (h *Handler) exportStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	job, ok := core.ExportJobByID(r.URL.Query().Get("id"))
	if !ok {
		json.NewEncoder(w).Encode(map[string]any{"running": false, "error": "任务不存在"})
		return
	}
	json.NewEncoder(w).Encode(map[string]any{
		"running": job.Running, "done": job.Done, "total": job.Total, "error": job.Err,
	})
}

func (h *Handler) downloadExport(w http.ResponseWriter, r *http.Request) {
	f, name, err := h.svc.OpenExportFile(r.URL.Query().Get("id"))
	if err != nil {
		http.Error(w, err.Error(), 404)
		return
	}
	defer f.Close()
	fi, _ := f.Stat()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
	if fi != nil {
		w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	}
	io.Copy(w, f)
}

// --- 保存的搜索 ---

func (h *Handler) saveSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	query := r.FormValue("query")
	if _, err := h.svc.Store.SaveSavedSearch(r.FormValue("name"), query); err != nil {
		http.Redirect(w, r, "/?q="+url.QueryEscape(query)+"&err="+url.QueryEscape("保存搜索失败："+err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/?q="+url.QueryEscape(query)+"&ok="+url.QueryEscape("搜索已保存到左导航"), http.StatusSeeOther)
}

func (h *Handler) deleteSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	h.svc.Store.DeleteSavedSearch(id)
	http.Redirect(w, r, "/?ok="+url.QueryEscape("保存的搜索已删除"), http.StatusSeeOther)
}
