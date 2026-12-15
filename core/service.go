package core

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
)

// Service is the application facade used by web and mcp layers.
type Service struct {
	Store *Store

	// OnNewMail is the legacy new-mail hook (account + count).
	// Prefer SubscribeNewMail / OnNewMailEvent for message details.
	OnNewMail func(account *Account, count int)
	// OnNewMailEvent, when set, receives every new-mail event.
	OnNewMailEvent func(ev *NewMailEvent)

	// New-mail subscribers (SSE, shells).
	notifyMu     sync.Mutex
	listeners    map[int]func(*NewMailEvent)
	nextListener int

	// Per-account sync gate: at most one sync per account at a time
	// (polling vs IDLE-triggered vs manual), with a pending flag so
	// a trigger that arrives mid-sync causes one follow-up pass
	// instead of being dropped or duplicating work.
	gateMu      sync.Mutex
	running     map[int64]bool
	pending     map[int64]bool
	pendingFull map[int64]bool // pending pass must be a full sync

	// IDLE workers + live sync status.
	idleMu      sync.Mutex
	idleCtx     context.Context
	idleWorkers map[int64]*idleWorker
	statusMu    sync.Mutex
	statuses    map[int64]*AccountSyncStatus
}

func NewService(store *Store) *Service {
	return &Service{
		Store:       store,
		running:     map[int64]bool{},
		pending:     map[int64]bool{},
		pendingFull: map[int64]bool{},
		idleWorkers: map[int64]*idleWorker{},
		statuses:    map[int64]*AccountSyncStatus{},
	}
}

// acquireSync claims the per-account sync slot; false (with pending
// marked) when a sync is already running. full=true means the
// pending follow-up must cover all folders, not just INBOX.
func (s *Service) acquireSync(id int64, full bool) bool {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	if s.running[id] {
		s.pending[id] = true
		if full {
			s.pendingFull[id] = true
		}
		return false
	}
	s.running[id] = true
	return true
}

// releaseSync releases the slot, or reports that a pending trigger
// asked for one more pass (slot stays claimed) and whether that
// pass must be a full sync.
func (s *Service) releaseSync(id int64) (rerun, full bool) {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	if s.pending[id] {
		s.pending[id] = false
		full = s.pendingFull[id]
		s.pendingFull[id] = false
		return true, full
	}
	delete(s.running, id)
	return false, false
}

// TestLogin verifies IMAP credentials without storing anything.
func (s *Service) TestLogin(email, host string, port int, authCode string) error {
	c, err := DialIMAP(host, port)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Login(email, authCode)
}

// TestLoginPOP3 verifies POP3 credentials without storing anything.
func (s *Service) TestLoginPOP3(email, host string, port int, security, authCode string) error {
	c, err := dialPOP3(host, port, security)
	if err != nil {
		return err
	}
	defer c.Quit()
	return c.Login(email, authCode)
}

// verifyInput checks credentials against the account's receiving
// protocol server.
func (s *Service) verifyInput(in AccountInput, authCode string) error {
	if in.Protocol == ProtocolPOP3 {
		return s.TestLoginPOP3(in.Email, in.POP3Host, in.POP3Port, in.POP3Security, authCode)
	}
	return s.TestLogin(in.Email, in.IMAPHost, in.IMAPPort, authCode)
}

func (s *Service) AddAccount(email, provider, host string, port int, authCode string, hr HistoryRange) (*Account, error) {
	return s.AddAccountFull(AccountInput{
		Email: email, Provider: provider, IMAPHost: host, IMAPPort: port,
		AuthCode: authCode, HistoryRange: hr,
	})
}

// AddAccountFull validates credentials before storing anything.
func (s *Service) AddAccountFull(in AccountInput) (*Account, error) {
	normalizeInput(&in)
	if !strings.Contains(in.Email, "@") {
		return nil, fmt.Errorf("邮箱地址无效")
	}
	if err := s.verifyInput(in, in.AuthCode); err != nil {
		return nil, err
	}
	acct, err := s.Store.CreateAccountFull(in)
	if err != nil {
		return nil, err
	}
	if acct.IsPOP3() {
		s.Store.EnsureLocalFolders(acct.ID)
	}
	s.RefreshIdleWorkers()
	go s.SyncAccount(acct.ID)
	return acct, nil
}

// UpdateAccountFull edits an account; when a new auth code is supplied
// (or the server identity/protocol changes) credentials are
// re-verified first.
func (s *Service) UpdateAccountFull(id int64, in AccountInput) (*Account, error) {
	old, err := s.Store.GetAccount(id)
	if err != nil {
		return nil, err
	}
	normalizeInput(&in)
	if !strings.Contains(in.Email, "@") {
		return nil, fmt.Errorf("邮箱地址无效")
	}
	code := in.AuthCode
	if code == "" {
		if code, err = s.Store.AccountAuthCode(id); err != nil {
			return nil, err
		}
	}
	identityChanged := in.Email != old.Email || in.Protocol != old.Protocol ||
		(in.Protocol == ProtocolIMAP && (in.IMAPHost != old.IMAPHost || in.IMAPPort != old.IMAPPort)) ||
		(in.Protocol == ProtocolPOP3 && (in.POP3Host != old.POP3Host || in.POP3Port != old.POP3Port))
	if in.AuthCode != "" || identityChanged {
		if err := s.verifyInput(in, code); err != nil {
			return nil, err
		}
	}
	acct, err := s.Store.UpdateAccount(id, in)
	if err != nil {
		return nil, err
	}
	if acct.IsPOP3() {
		s.Store.EnsureLocalFolders(acct.ID)
	}
	s.RefreshIdleWorkers()
	go s.SyncAccount(acct.ID)
	return acct, nil
}

// DeleteAccount removes an account and stops its IDLE worker.
func (s *Service) DeleteAccount(id int64) error {
	if err := s.Store.DeleteAccount(id); err != nil {
		return err
	}
	s.RefreshIdleWorkers()
	return nil
}

// dialIMAP / dialPOP3 are test hooks (fake servers in tests).
var dialIMAP = DialIMAP
var dialPOP3 = DialPOP3

// connect opens an authenticated IMAP connection (greeting wait +
// 163 ID command inside Login). POP3 accounts have no IMAP side.
func (s *Service) connect(acct *Account) (*IMAPClient, error) {
	if acct.IsPOP3() {
		return nil, fmt.Errorf("账号 %s 是 POP3 收信，没有 IMAP 服务器连接（整理仅本地）", acct.Email)
	}
	code, err := s.Store.AccountAuthCode(acct.ID)
	if err != nil {
		return nil, err
	}
	c, err := dialIMAP(acct.IMAPHost, acct.IMAPPort)
	if err != nil {
		return nil, err
	}
	if err := c.Login(acct.Email, code); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// connectPOP3 opens an authenticated POP3 connection.
func (s *Service) connectPOP3(acct *Account) (*POP3Client, error) {
	code, err := s.Store.AccountAuthCode(acct.ID)
	if err != nil {
		return nil, err
	}
	c, err := dialPOP3(acct.POP3Host, acct.POP3Port, acct.POP3Security)
	if err != nil {
		return nil, err
	}
	if err := c.Login(acct.Email, code); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// SyncAccount performs one incremental sync of the account (IMAP:
// INBOX + special folders; POP3: INBOX via UIDL). Concurrent
// triggers collapse into one follow-up pass via the sync gate.
func (s *Service) SyncAccount(id int64) error {
	if !s.acquireSync(id, true) {
		return nil // already running; pending pass queued
	}
	var err error
	for {
		err = s.doSyncAccount(id)
		if rerun, _ := s.releaseSync(id); !rerun {
			return err
		}
	}
}

func (s *Service) doSyncAccount(id int64) error {
	acct, err := s.Store.GetAccount(id)
	if err != nil {
		return err
	}
	initial := acct.LastSyncAt == nil
	if acct.IsPOP3() {
		err = s.syncPOP3Account(acct, initial)
	} else {
		err = s.syncAccountIMAP(acct, initial)
	}
	if err != nil {
		log.Printf("sync %s: %v", acct.Email, err)
		lastUID, validity, _ := s.Store.AccountSyncState(id)
		s.Store.UpdateSyncState(id, lastUID, validity, err.Error())
	}
	return err
}

func (s *Service) syncAccountIMAP(acct *Account, initial bool) error {
	c, err := s.connect(acct)
	if err != nil {
		return err
	}
	defer c.Close()
	return s.syncAccountIMAPWithClient(c, acct, initial)
}

func (s *Service) syncAccountIMAPWithClient(c *IMAPClient, acct *Account, initial bool) error {
	// Refresh the folder list; INBOX + special folders auto-sync,
	// user folders sync on demand (SyncFolder) to keep cycles cheap
	// and avoid Gmail virtual-folder duplication.
	var folders []*Folder
	if infos, err := c.ListFolderInfos(); err == nil && len(infos) > 0 {
		folders, _ = s.Store.UpsertFolders(acct.ID, infos)
	}
	if len(folders) == 0 {
		folders = []*Folder{{AccountID: acct.ID, Name: "INBOX", SpecialUse: FolderInbox, Selectable: true}}
	}
	var firstErr error
	for _, f := range folders {
		if !f.AutoSync() {
			continue
		}
		newMsgs, err := s.syncFolder(c, acct, f)
		if err != nil {
			log.Printf("sync %s folder %s: %v", acct.Email, f.Name, err)
			if f.Name == "INBOX" {
				firstErr = err
			}
			continue
		}
		if f.Name == "INBOX" && !initial {
			// Rules run on new INBOX mail before notification so
			// skip_notify can suppress the event; history imports
			// (initial) never run rules.
			s.emitNewMail(acct, s.ApplyRulesToNewMail(acct, newMsgs))
		}
	}
	return firstErr
}

// syncInboxOnClient incrementally syncs INBOX over an existing
// (IDLE) connection, honoring the sync gate: if a polling/manual
// sync is already running, queue its pending pass and return.
func (s *Service) syncInboxOnClient(c *IMAPClient, acct *Account) error {
	if !s.acquireSync(acct.ID, false) {
		return nil
	}
	var err error
	full := false
	for {
		fresh, gerr := s.Store.GetAccount(acct.ID)
		if gerr != nil {
			err = gerr
		} else if full {
			// A polling/manual full sync was queued while we held
			// the gate: run it on this connection, then re-SELECT
			// INBOX so IDLE resumes on the right mailbox.
			err = s.syncAccountIMAPWithClient(c, fresh, fresh.LastSyncAt == nil)
			if err == nil {
				_, err = c.Select("INBOX")
			}
			if err != nil {
				lastUID, validity, _ := s.Store.AccountSyncState(acct.ID)
				s.Store.UpdateSyncState(acct.ID, lastUID, validity, err.Error())
			}
		} else {
			f, ferr := s.Store.GetFolder(acct.ID, "INBOX")
			if ferr != nil {
				f = &Folder{AccountID: acct.ID, Name: "INBOX", SpecialUse: FolderInbox, Selectable: true}
			}
			var newMsgs []*Message
			newMsgs, err = s.syncFolder(c, fresh, f)
			if err == nil && fresh.LastSyncAt != nil {
				s.emitNewMail(fresh, s.ApplyRulesToNewMail(fresh, newMsgs))
			}
			if err != nil {
				lastUID, validity, _ := s.Store.AccountSyncState(acct.ID)
				s.Store.UpdateSyncState(acct.ID, lastUID, validity, err.Error())
			}
		}
		rerun, wantFull := s.releaseSync(acct.ID)
		if !rerun {
			return err
		}
		full = wantFull
	}
}

// SyncFolder syncs one folder on demand (user folders, or after a
// move into a folder that does not auto-sync). POP3 accounts only
// have a server INBOX; local folders need no sync.
func (s *Service) SyncFolder(accountID int64, folderName string) error {
	acct, err := s.Store.GetAccount(accountID)
	if err != nil {
		return err
	}
	if acct.IsPOP3() {
		if folderName == "INBOX" {
			return s.SyncAccount(accountID)
		}
		return fmt.Errorf("POP3 账号没有服务器文件夹 %q（本地文件夹无需同步）", folderName)
	}
	c, err := s.connect(acct)
	if err != nil {
		return err
	}
	defer c.Close()
	if infos, err := c.ListFolderInfos(); err == nil && len(infos) > 0 {
		s.Store.UpsertFolders(acct.ID, infos)
	}
	f, err := s.Store.GetFolder(accountID, folderName)
	if err != nil {
		f = &Folder{AccountID: accountID, Name: folderName, Selectable: true,
			SpecialUse: DetectSpecialUse(folderName, "", "")}
	}
	_, err = s.syncFolder(c, acct, f)
	return err
}

// syncFolder incrementally syncs one folder using its own cursor.
// Returns genuinely new messages (not previously stored).
func (s *Service) syncFolder(c *IMAPClient, acct *Account, f *Folder) ([]*Message, error) {
	info, err := c.Select(f.Name)
	if err != nil {
		return nil, err
	}
	lastUID, validity := f.LastUID, f.UIDValidity
	if f.Name == "INBOX" {
		// Account cursor is authoritative for INBOX (pre-v0.5 data,
		// one-time repair resyncs reset it there).
		if au, av, err := s.Store.AccountSyncState(acct.ID); err == nil {
			lastUID, validity = au, av
		}
	}
	if validity != 0 && info.UIDValidity != 0 && validity != info.UIDValidity {
		// Mailbox rebuilt: cached UIDs are meaningless, drop and resync.
		s.Store.db.Exec(`DELETE FROM messages WHERE account_id=? AND folder=?`, acct.ID, f.Name)
		lastUID = 0
	}

	var criteria string
	if lastUID > 0 {
		criteria = fmt.Sprintf("UID %d:*", lastUID+1)
	} else if since, ok := acct.HistoryRange.Since(acct.CreatedAt); ok {
		criteria = "SINCE " + since.Format("02-Jan-2006")
	} else {
		criteria = "ALL"
	}
	uids, err := c.UIDSearch(criteria)
	if err != nil {
		return nil, err
	}
	filtered := uids[:0]
	for _, u := range uids {
		if u > lastUID {
			filtered = append(filtered, u)
		}
	}
	uids = filtered

	var newMsgs []*Message
	maxUID := lastUID
	if acct.HistoryBackfill && lastUID == 0 {
		// History-range widening backfill: the search above covers
		// the wider window; only fetch UIDs not already stored, so
		// existing mail is neither re-downloaded nor duplicated.
		// (Cursor still advances past skipped UIDs.)
		missing := uids[:0]
		for _, u := range uids {
			if u > maxUID {
				maxUID = u
			}
			if !s.Store.MessageExists(acct.ID, f.Name, u) {
				missing = append(missing, u)
			}
		}
		uids = missing
	}
	const batch = 50
	for i := 0; i < len(uids); i += batch {
		end := min(i+batch, len(uids))
		fetched, err := c.UIDFetch(uids[i:end])
		if err != nil {
			return newMsgs, err
		}
		for _, fm := range fetched {
			m, err := ParseMessage(fm.Raw)
			if err != nil {
				continue
			}
			if m.Date.IsZero() {
				m.Date = fm.InternalDate
			}
			m.AccountID = acct.ID
			m.Folder = f.Name
			m.UID = fm.UID
			m.Size = fm.Size
			for _, fl := range fm.Flags {
				switch fl {
				case `\Seen`:
					m.Seen = true
				case `\Flagged`:
					m.Flagged = true
				case `\Deleted`:
					m.Deleted = true
				}
			}
			existed := s.Store.MessageExists(acct.ID, f.Name, fm.UID)
			if err := s.Store.UpsertMessage(m); err == nil && !existed {
				// Backfilled history (dated before the account was
				// added) is an import, not new mail: no rules/notify.
				if !(acct.HistoryBackfill && m.Date.Before(acct.CreatedAt)) {
					newMsgs = append(newMsgs, m)
				}
			}
			if fm.UID > maxUID {
				maxUID = fm.UID
			}
		}
	}

	s.reconcileFolder(c, acct, f)
	if err := s.Store.UpdateFolderSyncState(acct.ID, f.Name, maxUID, info.UIDValidity); err != nil {
		return newMsgs, err
	}
	return newMsgs, nil
}

// reconcileFolder aligns local state with the server for one folder:
// flags (seen/flagged/deleted) for recent messages, and removal of
// local rows whose UID vanished server-side (moved/expunged by
// another client). Best-effort: failures never fail the sync.
func (s *Service) reconcileFolder(c *IMAPClient, acct *Account, f *Folder) {
	local, err := s.Store.FolderMessageUIDs(acct.ID, f.Name)
	if err != nil || len(local) == 0 {
		return
	}
	// Vanished-UID check against the full server UID list. Local is a
	// subset (history range), so local-not-on-server means gone.
	if all, err := c.UIDSearch("ALL"); err == nil && (len(all) > 0 || len(local) == 0) {
		onServer := make(map[uint32]bool, len(all))
		for _, u := range all {
			onServer[u] = true
		}
		// Safety: an empty result while we hold mail is more likely a
		// server hiccup than a mass expunge; skip pruning then.
		if len(all) > 0 {
			for uid, id := range local {
				if !onServer[uid] {
					s.Store.DeleteMessageRow(id)
					delete(local, uid)
				}
			}
		}
	}
	// Flag reconciliation for the most recent 200 local messages
	// (including locally-hidden \Deleted ones, so an un-delete in
	// another client brings the message back).
	uids := make([]uint32, 0, len(local))
	for uid := range local {
		uids = append(uids, uid)
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
	if len(uids) > 200 {
		uids = uids[:200]
	}
	known := uids
	byUID := local
	if flags, err := c.UIDFetchFlags(known); err == nil {
		for uid, fl := range flags {
			id := byUID[uid]
			s.Store.SetMessageSeen(id, fl.Seen)
			s.Store.SetMessageFlagged(id, fl.Flagged)
			s.Store.SetMessageDeleted(id, fl.Deleted)
		}
	}
}

// MarkSeen updates local state and syncs \Seen back to the server.
// POP3 accounts: local only (no server flags exist).
func (s *Service) MarkSeen(messageID int64, seen bool) error {
	m, err := s.Store.GetMessage(messageID)
	if err != nil {
		return err
	}
	acct, err := s.Store.GetAccount(m.AccountID)
	if err != nil {
		return err
	}
	if acct.IsPOP3() {
		return s.Store.SetMessageSeen(messageID, seen)
	}
	c, err := s.connect(acct)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.Select(m.Folder); err != nil {
		return err
	}
	if err := c.UIDStoreSeen(m.UID, seen); err != nil {
		return err
	}
	return s.Store.SetMessageSeen(messageID, seen)
}

// RunSyncLoop runs IDLE workers plus per-account polling (each
// account's SyncIntervalMin; defaultInterval when unset). Polling
// continues for IDLE accounts too — it covers non-INBOX folders and
// flag reconciliation, and is the fallback when IDLE is unavailable.
// Ticks once a minute and syncs whatever is due.
func (s *Service) RunSyncLoop(ctx context.Context, defaultInterval time.Duration) {
	s.StartIdleManager(ctx)
	s.SyncAll()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.StopIdleWorkers()
			return
		case now := <-t.C:
			s.RefreshIdleWorkers()
			accounts, err := s.Store.ListAccounts()
			if err != nil {
				continue
			}
			for _, a := range accounts {
				interval := time.Duration(a.SyncIntervalMin) * time.Minute
				if interval <= 0 {
					interval = defaultInterval
				}
				if a.LastSyncAt == nil || now.Sub(*a.LastSyncAt) >= interval {
					s.SyncAccount(a.ID)
				}
			}
		}
	}
}

// SyncAll syncs every account once, sequentially.
func (s *Service) SyncAll() {
	accounts, err := s.Store.ListAccounts()
	if err != nil {
		return
	}
	for _, a := range accounts {
		s.SyncAccount(a.ID)
	}
}
