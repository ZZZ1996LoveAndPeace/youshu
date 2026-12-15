package core

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Organize semantics (v0.5):
//
//   - Star: \Flagged stored back to the server.
//   - Move: UID MOVE when advertised, else UID COPY + \Deleted +
//     expunge. Local row follows via COPYUID when reported;
//     otherwise it is dropped and the destination folder resyncs.
//   - Delete: move to the account's Trash folder. When the account
//     has no trash folder, the message is marked \Deleted on the
//     server and hidden locally — it still exists server-side until
//     some client expunges. The UI says so.
//   - Archive: move to the Archive folder, creating "Archive" when
//     the account has none and the server allows CREATE.
//   - Purge: permanently expunge (\Deleted + UID EXPUNGE/EXPUNGE).
//     Irreversible; MCP requires the dedicated mail:purge permission.
//
// POP3 accounts: every organize operation is local-only (POP3 has no
// flags/folders). Read/star flip local state; move/delete/archive
// move between local folders; purge deletes the local row (the UIDL
// stays remembered so the mail is not re-downloaded, and the server
// copy is untouched unless the account's delete-after-download
// policy already removed it at sync time). UI and MCP say so.

// MarkFlagged stars/unstars a message, syncing \Flagged to the server.
func (s *Service) MarkFlagged(messageID int64, flagged bool) error {
	return s.storeFlag(messageID, `\Flagged`, flagged,
		func(id int64) error { return s.Store.SetMessageFlagged(id, flagged) })
}

func (s *Service) storeFlag(messageID int64, flag string, add bool, local func(int64) error) error {
	m, err := s.Store.GetMessage(messageID)
	if err != nil {
		return err
	}
	acct, err := s.Store.GetAccount(m.AccountID)
	if err != nil {
		return err
	}
	if acct.IsPOP3() {
		return local(messageID) // POP3: local only, no server flags
	}
	c, err := s.connect(acct)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.Select(m.Folder); err != nil {
		return err
	}
	if err := c.UIDStoreFlags([]uint32{m.UID}, flag, add); err != nil {
		return err
	}
	return local(messageID)
}

// ResolveFolderName maps a user/MCP folder reference — raw name,
// display name, or special keyword (inbox/sent/drafts/trash/junk/
// archive) — to the account's raw IMAP folder name.
func (s *Service) ResolveFolderName(accountID int64, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("未指定目标文件夹")
	}
	if strings.EqualFold(ref, "INBOX") {
		return "INBOX", nil
	}
	if acct, err := s.Store.GetAccount(accountID); err == nil && acct.IsPOP3() {
		s.Store.EnsureLocalFolders(accountID)
	}
	folders, err := s.Store.ListFolders(accountID)
	if err != nil {
		return "", err
	}
	kind := strings.ToLower(ref)
	for _, f := range folders {
		if f.Name == ref || f.DisplayName == ref || f.Label() == ref {
			return f.Name, nil
		}
	}
	for _, f := range folders {
		if f.SpecialUse == kind && f.Selectable {
			return f.Name, nil
		}
	}
	return "", fmt.Errorf("账号没有文件夹 %q（先同步一次刷新文件夹列表）", ref)
}

// moveWithClient moves messages (same account+source folder, already
// SELECTed) to dest and reconciles local rows. Returns per-message
// errors keyed by local ID; absent = success.
func (s *Service) moveWithClient(c *IMAPClient, acct *Account, msgs []*Message, dest string) map[int64]error {
	errs := map[int64]error{}
	if len(msgs) == 0 {
		return errs
	}
	uids := make([]uint32, len(msgs))
	for i, m := range msgs {
		uids[i] = m.UID
	}
	var mapping map[uint32]uint32
	moved := false
	if c.HasCap("MOVE") {
		m, err := c.UIDMove(uids, dest)
		if err == nil {
			mapping, moved = m, true
		} else if _, serr := c.Select(msgs[0].Folder); serr != nil {
			// MOVE refused and folder state disturbed beyond repair.
			for _, msg := range msgs {
				errs[msg.ID] = err
			}
			return errs
		}
		// Advertised but refused (some CN servers): fall through to
		// COPY + \Deleted + expunge below.
	}
	if !moved {
		m, err := c.UIDCopy(uids, dest)
		if err != nil {
			for _, msg := range msgs {
				errs[msg.ID] = fmt.Errorf("移动失败: %w", err)
			}
			return errs
		}
		mapping = m
		if err := c.UIDStoreFlags(uids, `\Deleted`, true); err != nil {
			for _, msg := range msgs {
				errs[msg.ID] = fmt.Errorf("已复制到目标文件夹，但原邮件标记删除失败: %w", err)
			}
			return errs
		}
		// Best-effort expunge; a leftover \Deleted original is hidden
		// locally and reconciled on next sync.
		c.UIDExpunge(uids)
	}
	needResync := false
	for _, msg := range msgs {
		if newUID, ok := mapping[msg.UID]; ok && newUID > 0 {
			if err := s.Store.UpdateMessageFolderUID(msg.ID, dest, newUID); err != nil {
				// Destination already holds a synced copy of this UID.
				s.Store.DeleteMessageRow(msg.ID)
				needResync = true
			}
		} else {
			s.Store.DeleteMessageRow(msg.ID)
			needResync = true
		}
	}
	if needResync {
		// Re-fetch destination so moved mail appears with correct
		// UIDs even when the server gave no COPYUID.
		if f, err := s.Store.GetFolder(acct.ID, dest); err == nil {
			s.syncFolder(c, acct, f)
		} else {
			s.syncFolder(c, acct, &Folder{AccountID: acct.ID, Name: dest, Selectable: true})
		}
	}
	return errs
}

// MoveMessage moves one message to a folder (raw name, display name
// or special keyword).
func (s *Service) MoveMessage(messageID int64, destRef string) error {
	res := s.BatchOrganize([]int64{messageID}, BatchMove, destRef)
	if res.Failed > 0 {
		return res.FirstError()
	}
	return nil
}

// DeleteMessage moves a message to Trash, or marks \Deleted and
// hides it locally when the account has no trash folder.
func (s *Service) DeleteMessage(messageID int64) error {
	res := s.BatchOrganize([]int64{messageID}, BatchDelete, "")
	if res.Failed > 0 {
		return res.FirstError()
	}
	return nil
}

// ArchiveMessage moves a message to the Archive folder.
func (s *Service) ArchiveMessage(messageID int64) error {
	res := s.BatchOrganize([]int64{messageID}, BatchArchive, "")
	if res.Failed > 0 {
		return res.FirstError()
	}
	return nil
}

// PurgeMessage permanently expunges a message. Irreversible.
func (s *Service) PurgeMessage(messageID int64) error {
	res := s.BatchOrganize([]int64{messageID}, BatchPurge, "")
	if res.Failed > 0 {
		return res.FirstError()
	}
	return nil
}

// Batch actions for BatchOrganize / the web bulk toolbar.
const (
	BatchRead    = "read"
	BatchUnread  = "unread"
	BatchStar    = "star"
	BatchUnstar  = "unstar"
	BatchMove    = "move"
	BatchDelete  = "delete"
	BatchArchive = "archive"
	BatchPurge   = "purge"
)

// BatchResult reports per-message outcomes of a bulk operation.
type BatchResult struct {
	Action string           `json:"action"`
	OK     int              `json:"ok"`
	Failed int              `json:"failed"`
	Errors map[int64]string `json:"errors,omitempty"`
	Note   string           `json:"note,omitempty"`
}

func (r *BatchResult) FirstError() error {
	ids := make([]int64, 0, len(r.Errors))
	for id := range r.Errors {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) > 0 {
		return fmt.Errorf("%s", r.Errors[ids[0]])
	}
	return fmt.Errorf("操作失败")
}

// BatchOrganize applies one action to many messages, grouping by
// account (one connection each) and source folder. destRef is only
// used by BatchMove and is resolved per account, so a cross-account
// selection can move to e.g. "archive" everywhere.
func (s *Service) BatchOrganize(ids []int64, action, destRef string) *BatchResult {
	res := &BatchResult{Action: action, Errors: map[int64]string{}}
	byAccount := map[int64][]*Message{}
	for _, id := range ids {
		m, err := s.Store.GetMessage(id)
		if err != nil {
			res.Errors[id] = "邮件不存在"
			continue
		}
		byAccount[m.AccountID] = append(byAccount[m.AccountID], m)
	}
	for accountID, msgs := range byAccount {
		s.batchAccount(accountID, msgs, action, destRef, res)
	}
	res.Failed = len(res.Errors)
	res.OK = len(ids) - res.Failed
	if res.OK < 0 {
		res.OK = 0
	}
	return res
}

func (s *Service) batchAccount(accountID int64, msgs []*Message, action, destRef string, res *BatchResult) {
	acct, err := s.Store.GetAccount(accountID)
	if err != nil {
		for _, m := range msgs {
			res.Errors[m.ID] = err.Error()
		}
		return
	}
	if acct.IsPOP3() {
		s.batchAccountLocal(acct, msgs, action, destRef, res)
		return
	}
	// Resolve destination for move-like actions before connecting.
	dest := ""
	switch action {
	case BatchMove:
		dest, err = s.ResolveFolderName(accountID, destRef)
		if err != nil {
			for _, m := range msgs {
				res.Errors[m.ID] = err.Error()
			}
			return
		}
	case BatchDelete:
		if f, ferr := s.Store.SpecialFolder(accountID, FolderTrash); ferr == nil {
			dest = f.Name
		} // else dest stays "": \Deleted + local hide
	case BatchArchive:
		if f, ferr := s.Store.SpecialFolder(accountID, FolderArchive); ferr == nil {
			dest = f.Name
		} // else created below once connected
	}
	c, err := s.connect(acct)
	if err != nil {
		for _, m := range msgs {
			res.Errors[m.ID] = err.Error()
		}
		return
	}
	defer c.Close()
	if action == BatchArchive && dest == "" {
		if err := c.CreateFolder("Archive"); err != nil {
			for _, m := range msgs {
				res.Errors[m.ID] = "该账号没有归档文件夹且创建失败: " + err.Error()
			}
			return
		}
		dest = "Archive"
		if infos, err := c.ListFolderInfos(); err == nil {
			s.Store.UpsertFolders(accountID, infos)
		}
	}
	// Group by source folder; SELECT once per folder.
	byFolder := map[string][]*Message{}
	for _, m := range msgs {
		byFolder[m.Folder] = append(byFolder[m.Folder], m)
	}
	for folder, group := range byFolder {
		if _, err := c.Select(folder); err != nil {
			for _, m := range group {
				res.Errors[m.ID] = err.Error()
			}
			continue
		}
		s.batchFolder(c, acct, group, action, dest, res)
	}
}

// batchAccountLocal applies organize actions to POP3 mail entirely
// locally: flags flip in the DB, move/delete/archive re-home rows
// between local folders with fresh local UIDs, purge deletes rows
// (UIDLs stay remembered; server copies untouched).
func (s *Service) batchAccountLocal(acct *Account, msgs []*Message, action, destRef string, res *BatchResult) {
	s.Store.EnsureLocalFolders(acct.ID)
	res.Note = "POP3 账号：已读/星标/移动/删除仅本地生效，不同步服务器"
	dest := ""
	var err error
	switch action {
	case BatchMove:
		dest, err = s.ResolveFolderName(acct.ID, destRef)
	case BatchDelete:
		dest = "Trash"
	case BatchArchive:
		dest = "Archive"
	}
	if err != nil {
		for _, m := range msgs {
			res.Errors[m.ID] = err.Error()
		}
		return
	}
	for _, m := range msgs {
		switch action {
		case BatchRead:
			s.Store.SetMessageSeen(m.ID, true)
		case BatchUnread:
			s.Store.SetMessageSeen(m.ID, false)
		case BatchStar:
			s.Store.SetMessageFlagged(m.ID, true)
		case BatchUnstar:
			s.Store.SetMessageFlagged(m.ID, false)
		case BatchMove, BatchDelete, BatchArchive:
			if m.Folder == dest {
				if action == BatchDelete {
					res.Errors[m.ID] = "邮件已在回收站，彻底删除请用「彻底删除」"
				} else {
					res.Errors[m.ID] = "邮件已在目标文件夹"
				}
				continue
			}
			uid := s.Store.NextLocalUID(acct.ID, dest)
			if err := s.Store.UpdateMessageFolderUID(m.ID, dest, uid); err != nil {
				res.Errors[m.ID] = err.Error()
			}
		case BatchPurge:
			if err := s.Store.DeleteMessageRow(m.ID); err != nil {
				res.Errors[m.ID] = err.Error()
			}
		default:
			res.Errors[m.ID] = fmt.Sprintf("未知操作 %q", action)
		}
	}
}

func (s *Service) batchFolder(c *IMAPClient, acct *Account, group []*Message, action, dest string, res *BatchResult) {
	uids := make([]uint32, len(group))
	for i, m := range group {
		uids[i] = m.UID
	}
	failAll := func(err error) {
		for _, m := range group {
			res.Errors[m.ID] = err.Error()
		}
	}
	switch action {
	case BatchRead, BatchUnread, BatchStar, BatchUnstar:
		flag, add := `\Seen`, action == BatchRead
		if action == BatchStar || action == BatchUnstar {
			flag, add = `\Flagged`, action == BatchStar
		}
		if err := c.UIDStoreFlags(uids, flag, add); err != nil {
			failAll(err)
			return
		}
		for _, m := range group {
			if flag == `\Seen` {
				s.Store.SetMessageSeen(m.ID, add)
			} else {
				s.Store.SetMessageFlagged(m.ID, add)
			}
		}
	case BatchMove, BatchArchive:
		var todo []*Message
		for _, m := range group {
			if m.Folder == dest {
				res.Errors[m.ID] = "邮件已在目标文件夹"
			} else {
				todo = append(todo, m)
			}
		}
		for id, err := range s.moveWithClient(c, acct, todo, dest) {
			res.Errors[id] = err.Error()
		}
	case BatchDelete:
		if dest == "" {
			// No trash folder: \Deleted on server + local hide.
			if err := c.UIDStoreFlags(uids, `\Deleted`, true); err != nil {
				failAll(err)
				return
			}
			for _, m := range group {
				s.Store.SetMessageDeleted(m.ID, true)
			}
			res.Note = "该账号没有回收站文件夹：已在服务器标记删除并本地隐藏，服务器上仍保留至其他客户端清理"
			return
		}
		var todo []*Message
		for _, m := range group {
			if m.Folder == dest {
				res.Errors[m.ID] = "邮件已在回收站，彻底删除请用「彻底删除」"
			} else {
				todo = append(todo, m)
			}
		}
		for id, err := range s.moveWithClient(c, acct, todo, dest) {
			res.Errors[id] = err.Error()
		}
	case BatchPurge:
		if err := c.UIDStoreFlags(uids, `\Deleted`, true); err != nil {
			failAll(err)
			return
		}
		if err := c.UIDExpunge(uids); err != nil {
			failAll(fmt.Errorf("彻底删除失败: %w", err))
			return
		}
		for _, m := range group {
			s.Store.DeleteMessageRow(m.ID)
		}
	default:
		failAll(fmt.Errorf("未知操作 %q", action))
	}
}

// --- attachments ---

// EnsureAttachments backfills attachment metadata for messages synced
// before v0.5 (metadata unknown) by fetching the raw message once.
func (s *Service) EnsureAttachments(messageID int64) ([]AttachmentMeta, error) {
	atts, err := s.Store.ListAttachments(messageID)
	if err != nil || len(atts) > 0 {
		return atts, err
	}
	m, err := s.Store.GetMessage(messageID)
	if err != nil {
		return nil, err
	}
	if !m.HasAttach {
		return atts, nil
	}
	acct, err := s.Store.GetAccount(m.AccountID)
	if err != nil {
		return nil, err
	}
	var raw []byte
	if acct.IsPOP3() {
		raw, err = s.pop3RetrieveRaw(acct, m.POP3UIDL)
		if err != nil {
			return nil, err
		}
	} else {
		c, err := s.connect(acct)
		if err != nil {
			return nil, err
		}
		defer c.Close()
		if _, err := c.Select(m.Folder); err != nil {
			return nil, err
		}
		fetched, err := c.UIDFetch([]uint32{m.UID})
		if err != nil || len(fetched) == 0 {
			return nil, fmt.Errorf("拉取邮件失败: %v", err)
		}
		raw = fetched[0].Raw
	}
	parsed, err := ParseMessage(raw)
	if err != nil {
		return nil, err
	}
	if err := s.Store.ReplaceAttachments(messageID, parsed.Attachments); err != nil {
		return nil, err
	}
	return s.Store.ListAttachments(messageID)
}

// DownloadAttachment returns one attachment's decoded bytes, fetched
// on demand via BODY.PEEK[part] (full-message fallback) and cached
// under the data directory keyed by account/folder/uid/part.
func (s *Service) DownloadAttachment(messageID, attachmentID int64) (filename, contentType string, data []byte, err error) {
	m, err := s.Store.GetMessage(messageID)
	if err != nil {
		return "", "", nil, err
	}
	att, err := s.Store.GetAttachment(messageID, attachmentID)
	if err != nil {
		// Metadata may not exist yet for pre-v0.5 mail.
		if _, err2 := s.EnsureAttachments(messageID); err2 == nil {
			att, err = s.Store.GetAttachment(messageID, attachmentID)
		}
		if err != nil {
			return "", "", nil, fmt.Errorf("附件不存在")
		}
	}
	cachePath := filepath.Join(s.Store.DataDir(), "attachments",
		fmt.Sprintf("%d-%s-%d-%s", m.AccountID, sanitizePath(m.Folder), m.UID, att.PartID))
	if cached, err := os.ReadFile(cachePath); err == nil && len(cached) > 0 {
		return att.Filename, att.ContentType, cached, nil
	}
	acct, err := s.Store.GetAccount(m.AccountID)
	if err != nil {
		return "", "", nil, err
	}
	if acct.IsPOP3() {
		// No partial fetch in POP3: re-download by UIDL, extract part.
		raw, rerr := s.pop3RetrieveRaw(acct, m.POP3UIDL)
		if rerr != nil {
			return "", "", nil, rerr
		}
		data, err = ExtractAttachmentData(raw, att.PartID)
		if err != nil {
			return "", "", nil, err
		}
	} else {
		c, err := s.connect(acct)
		if err != nil {
			return "", "", nil, err
		}
		defer c.Close()
		if _, err := c.Select(m.Folder); err != nil {
			return "", "", nil, err
		}
		rawPart, perr := c.UIDFetchPart(m.UID, att.PartID)
		if perr == nil && len(rawPart) > 0 {
			data = DecodeTransferBytes(rawPart, att.Encoding)
		} else {
			fetched, ferr := c.UIDFetch([]uint32{m.UID})
			if ferr != nil || len(fetched) == 0 {
				return "", "", nil, fmt.Errorf("附件拉取失败: %v", ferr)
			}
			data, err = ExtractAttachmentData(fetched[0].Raw, att.PartID)
			if err != nil {
				return "", "", nil, err
			}
		}
	}
	if len(data) <= 50<<20 {
		os.MkdirAll(filepath.Dir(cachePath), 0o755)
		os.WriteFile(cachePath, data, 0o644)
	}
	return att.Filename, att.ContentType, data, nil
}

func sanitizePath(s string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", "..", "_")
	return r.Replace(s)
}
