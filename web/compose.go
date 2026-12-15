package web

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/youshu/youshu/core"
)

// composeForm is the write-mail page state.
type composeForm struct {
	DraftID     int64
	AccountID   int64
	Source      string // draft source when editing (ai => approval banner)
	To, Cc, Bcc string
	Subject     string
	Body        string
	InReplyTo   string
	References  string
	Attachments []core.Attachment
}

func (h *Handler) composePage(w http.ResponseWriter, r *http.Request) {
	accounts, _ := h.svc.Store.ListAccounts()
	if len(accounts) == 0 {
		http.Redirect(w, r, "/settings/accounts?err=请先添加邮箱账号再写信", http.StatusSeeOther)
		return
	}
	q := r.URL.Query()
	form := composeForm{AccountID: accounts[0].ID}
	if id, _ := strconv.ParseInt(q.Get("account"), 10, 64); id > 0 {
		form.AccountID = id
	}
	switch {
	case q.Get("draft") != "":
		id, _ := strconv.ParseInt(q.Get("draft"), 10, 64)
		d, err := h.svc.Store.GetDraft(id)
		if err != nil {
			http.Error(w, "草稿不存在", 404)
			return
		}
		form = composeForm{
			DraftID: d.ID, AccountID: d.AccountID, Source: d.Source,
			To: strings.Join(d.To, ", "), Cc: strings.Join(d.Cc, ", "),
			Bcc: strings.Join(d.Bcc, ", "), Subject: d.Subject, Body: d.Body,
			InReplyTo: d.InReplyTo, References: d.References, Attachments: d.Attachments,
		}
	case q.Get("reply") != "" || q.Get("replyall") != "" || q.Get("forward") != "":
		mode, idStr := "reply", q.Get("reply")
		if q.Get("replyall") != "" {
			mode, idStr = "replyall", q.Get("replyall")
		}
		if q.Get("forward") != "" {
			mode, idStr = "forward", q.Get("forward")
		}
		id, _ := strconv.ParseInt(idStr, 10, 64)
		m, err := h.svc.Store.GetMessage(id)
		if err != nil {
			http.Error(w, "原邮件不存在", 404)
			return
		}
		acct, _ := h.svc.Store.GetAccount(m.AccountID)
		self := ""
		if acct != nil {
			self = acct.Email
			form.AccountID = acct.ID
		}
		to, cc, subj, body, irt, refs := core.ReplyContent(m, mode, self)
		form.To = strings.Join(to, ", ")
		form.Cc = strings.Join(cc, ", ")
		form.Subject, form.Body = subj, body
		form.InReplyTo, form.References = irt, refs
		if acct != nil {
			form.Bcc = acct.DefaultBCC
			form.Body = withSignature(form.Body, acct.Signature)
		}
	default:
		if acct, err := h.svc.Store.GetAccount(form.AccountID); err == nil {
			form.Bcc = acct.DefaultBCC
			form.Body = withSignature("", acct.Signature)
		}
	}
	data := h.navData()
	data["Page"] = "compose"
	data["Form"] = form
	data["MaxAttachMB"] = core.MaxAttachmentBytes >> 20
	data["MaxTotalMB"] = core.MaxOutgoingBytes >> 20
	flash(data, r)
	h.render(w, "compose", data)
}

func withSignature(body, sig string) string {
	sig = strings.TrimSpace(sig)
	if sig == "" || strings.Contains(body, sig) {
		return body
	}
	if strings.TrimSpace(body) == "" {
		return "\n\n" + sig + "\n"
	}
	return strings.TrimRight(body, "\n") + "\n\n" + sig + "\n"
}

// parseComposeForm reads the multipart compose submission.
func parseComposeForm(r *http.Request) (*composeForm, []core.Attachment, error) {
	r.Body = http.MaxBytesReader(nil, r.Body, (core.MaxOutgoingBytes)+(2<<20))
	if err := r.ParseMultipartForm(4 << 20); err != nil && err != http.ErrNotMultipart {
		return nil, nil, fmt.Errorf("表单解析失败（附件可能过大）: %v", err)
	}
	f := &composeForm{
		To: r.FormValue("to"), Cc: r.FormValue("cc"), Bcc: r.FormValue("bcc"),
		Subject: r.FormValue("subject"), Body: r.FormValue("body"),
		InReplyTo: r.FormValue("in_reply_to"), References: r.FormValue("references"),
	}
	f.DraftID, _ = strconv.ParseInt(r.FormValue("draft_id"), 10, 64)
	f.AccountID, _ = strconv.ParseInt(r.FormValue("account_id"), 10, 64)
	var atts []core.Attachment
	if r.MultipartForm != nil {
		for _, fh := range r.MultipartForm.File["attachments"] {
			if fh.Size == 0 {
				continue
			}
			if fh.Size > core.MaxAttachmentBytes {
				return nil, nil, fmt.Errorf("附件 %s 超过单文件上限 %dMB", fh.Filename, core.MaxAttachmentBytes>>20)
			}
			file, err := fh.Open()
			if err != nil {
				return nil, nil, err
			}
			data, err := io.ReadAll(io.LimitReader(file, core.MaxAttachmentBytes+1))
			file.Close()
			if err != nil {
				return nil, nil, err
			}
			ct := fh.Header.Get("Content-Type")
			if ct == "" || ct == "application/octet-stream" {
				if byExt := mime.TypeByExtension(filepath.Ext(fh.Filename)); byExt != "" {
					ct = byExt
				}
			}
			atts = append(atts, core.Attachment{Filename: fh.Filename, ContentType: ct, Data: data, Size: len(data)})
		}
	}
	return f, atts, nil
}

func (f *composeForm) outgoing(atts []core.Attachment) (*core.Outgoing, error) {
	to, err := core.ParseAddressList(f.To)
	if err != nil {
		return nil, err
	}
	cc, err := core.ParseAddressList(f.Cc)
	if err != nil {
		return nil, err
	}
	bcc, err := core.ParseAddressList(f.Bcc)
	if err != nil {
		return nil, err
	}
	return &core.Outgoing{
		AccountID: f.AccountID, To: to, Cc: cc, Bcc: bcc,
		Subject: f.Subject, Body: f.Body,
		InReplyTo: f.InReplyTo, References: f.References, Attachments: atts,
	}, nil
}

// existingAttachments returns stored draft attachments when the form
// uploaded none (keep-attachments semantics on edit/send).
func (h *Handler) mergeAttachments(form *composeForm, uploaded []core.Attachment) []core.Attachment {
	if len(uploaded) > 0 {
		return uploaded
	}
	if form.DraftID > 0 {
		if d, err := h.svc.Store.GetDraft(form.DraftID); err == nil {
			return d.Attachments
		}
	}
	return nil
}

func (h *Handler) composeSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	form, uploaded, err := parseComposeForm(r)
	if err != nil {
		h.composeError(w, r, err)
		return
	}
	atts := h.mergeAttachments(form, uploaded)
	out, err := form.outgoing(atts)
	if err != nil {
		h.composeError(w, r, err)
		return
	}
	source := core.DraftSourceUI
	if form.DraftID > 0 {
		if d, err := h.svc.Store.GetDraft(form.DraftID); err == nil {
			source = d.Source // editing an AI draft keeps its origin
		}
	}
	d, err := h.svc.Store.SaveDraft(&core.Draft{
		ID: form.DraftID, AccountID: out.AccountID, Source: source,
		To: out.To, Cc: out.Cc, Bcc: out.Bcc, Subject: out.Subject, Body: out.Body,
		InReplyTo: out.InReplyTo, References: out.References, Attachments: atts,
	})
	if err != nil {
		h.composeError(w, r, err)
		return
	}
	if r.FormValue("autosave") == "1" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "draft_id": d.ID})
		return
	}
	http.Redirect(w, r, "/drafts?ok=草稿已保存", http.StatusSeeOther)
}

func (h *Handler) composeSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	form, uploaded, err := parseComposeForm(r)
	if err != nil {
		h.composeError(w, r, err)
		return
	}
	atts := h.mergeAttachments(form, uploaded)
	out, err := form.outgoing(atts)
	if err != nil {
		h.composeError(w, r, err)
		return
	}
	// Persist latest edits into the draft first, then send it, so the
	// approval record matches exactly what was on screen.
	if form.DraftID > 0 {
		if _, err := h.svc.Store.SaveDraft(&core.Draft{
			ID: form.DraftID, AccountID: out.AccountID,
			To: out.To, Cc: out.Cc, Bcc: out.Bcc, Subject: out.Subject, Body: out.Body,
			InReplyTo: out.InReplyTo, References: out.References, Attachments: atts,
		}); err != nil {
			h.composeError(w, r, err)
			return
		}
		sent, err := h.svc.SendDraft(form.DraftID, true)
		if err != nil {
			h.composeError(w, r, fmt.Errorf("发送失败: %v", err))
			return
		}
		_ = sent
	} else {
		if _, err := h.svc.SendMail(out, core.SentSourceUI); err != nil {
			h.composeError(w, r, fmt.Errorf("发送失败: %v", err))
			return
		}
	}
	http.Redirect(w, r, "/sent?ok=邮件已发送", http.StatusSeeOther)
}

func (h *Handler) composeError(w http.ResponseWriter, r *http.Request, err error) {
	if r.FormValue("autosave") == "1" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	// Re-render with the submitted content preserved.
	form, _, _ := parseComposeForm(r)
	accounts, _ := h.svc.Store.ListAccounts()
	data := h.navData()
	data["Page"] = "compose"
	if form == nil {
		form = &composeForm{}
		if len(accounts) > 0 {
			form.AccountID = accounts[0].ID
		}
	}
	data["Form"] = *form
	data["Error"] = err.Error()
	data["MaxAttachMB"] = core.MaxAttachmentBytes >> 20
	data["MaxTotalMB"] = core.MaxOutgoingBytes >> 20
	h.render(w, "compose", data)
}

func (h *Handler) draftsPage(w http.ResponseWriter, r *http.Request) {
	drafts, _ := h.svc.Store.ListDrafts(100)
	data := h.navData()
	data["Page"] = "drafts"
	data["Drafts"] = drafts
	flash(data, r)
	h.render(w, "drafts", data)
}

func (h *Handler) draftDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	h.svc.Store.DeleteDraft(id)
	http.Redirect(w, r, "/drafts?ok=草稿已删除", http.StatusSeeOther)
}

func (h *Handler) sentPage(w http.ResponseWriter, r *http.Request) {
	sent, _ := h.svc.Store.ListSent(100, false)
	data := h.navData()
	data["Page"] = "sent"
	data["Sent"] = sent
	if id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64); id > 0 {
		if m, err := h.svc.Store.GetSent(id); err == nil {
			data["M"] = m
		}
	}
	flash(data, r)
	h.render(w, "sent", data)
}
