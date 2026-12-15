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

	mu      sync.Mutex
	syncing map[int64]bool
	// OnNewMail is the reserved new-mail event hook (notifications are
	// implemented per-platform in packaging/shell layers, not in core).
	OnNewMail func(account *Account, count int)
}

func NewService(store *Store) *Service {
	return &Service{Store: store, syncing: map[int64]bool{}}
}

// TestLogin verifies credentials without storing anything.
func (s *Service) TestLogin(email, host string, port int, authCode string) error {
	c, err := DialIMAP(host, port)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Login(email, authCode)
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
	if in.Protocol != "imap" {
		return nil, fmt.Errorf("暂只支持 IMAP 收信（POP3 即将支持）")
	}
	if err := s.TestLogin(in.Email, in.IMAPHost, in.IMAPPort, in.AuthCode); err != nil {
		return nil, err
	}
	acct, err := s.Store.CreateAccountFull(in)
	if err != nil {
		return nil, err
	}
	go s.SyncAccount(acct.ID)
	return acct, nil
}

// UpdateAccountFull edits an account; when a new auth code is supplied
// (or the server identity changes) credentials are re-verified first.
func (s *Service) UpdateAccountFull(id int64, in AccountInput) (*Account, error) {
	old, err := s.Store.GetAccount(id)
	if err != nil {
		return nil, err
	}
	normalizeInput(&in)
	if !strings.Contains(in.Email, "@") {
		return nil, fmt.Errorf("邮箱地址无效")
	}
	if in.Protocol != "imap" {
		return nil, fmt.Errorf("暂只支持 IMAP 收信（POP3 即将支持）")
	}
	code := in.AuthCode
	if code == "" {
		if code, err = s.Store.AccountAuthCode(id); err != nil {
			return nil, err
		}
	}
	if in.AuthCode != "" || in.Email != old.Email || in.IMAPHost != old.IMAPHost || in.IMAPPort != old.IMAPPort {
		if err := s.TestLogin(in.Email, in.IMAPHost, in.IMAPPort, code); err != nil {
			return nil, err
		}
	}
	acct, err := s.Store.UpdateAccount(id, in)
	if err != nil {
		return nil, err
	}
	go s.SyncAccount(acct.ID)
	return acct, nil
}

// dialIMAP is a test hook (fake IMAP servers in organize tests).
var dialIMAP = DialIMAP

func (s *Service) connect(acct *Account) (*IMAPClient, error) {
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

// SyncAccount performs one incremental sync of INBOX.
func (s *Service) SyncAccount(id int64) error {
	s.mu.Lock()
	if s.syncing[id] {
		s.mu.Unlock()
		return nil
	}
	s.syncing[id] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.syncing, id)
		s.mu.Unlock()
	}()

	acct, err := s.Store.GetAccount(id)
	if err != nil {
		return err
	}
	err = s.syncAccount(acct)
	if err != nil {
		log.Printf("sync %s: %v", acct.Email, err)
		lastUID, validity, _ := s.Store.AccountSyncState(id)
		s.Store.UpdateSyncState(id, lastUID, validity, err.Error())
	}
	return err
}

func (s *Service) syncAccount(acct *Account) error {
	c, err := s.connect(acct)
	if err != nil {
		return err
	}
	defer c.Close()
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
		n, err := s.syncFolder(c, acct, f)
		if err != nil {
			log.Printf("sync %s folder %s: %v", acct.Email, f.Name, err)
			if f.Name == "INBOX" {
				firstErr = err
			}
			continue
		}
		if f.Name == "INBOX" && n > 0 && s.OnNewMail != nil {
			s.OnNewMail(acct, n)
		}
	}
	return firstErr
}

// SyncFolder syncs one folder on demand (user folders, or after a
// move into a folder that does not auto-sync).
func (s *Service) SyncFolder(accountID int64, folderName string) error {
	acct, err := s.Store.GetAccount(accountID)
	if err != nil {
		return err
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
// Returns the number of newly fetched messages.
func (s *Service) syncFolder(c *IMAPClient, acct *Account, f *Folder) (int, error) {
	info, err := c.Select(f.Name)
	if err != nil {
		return 0, err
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
		return 0, err
	}
	filtered := uids[:0]
	for _, u := range uids {
		if u > lastUID {
			filtered = append(filtered, u)
		}
	}
	uids = filtered

	newCount := 0
	maxUID := lastUID
	const batch = 50
	for i := 0; i < len(uids); i += batch {
		end := min(i+batch, len(uids))
		fetched, err := c.UIDFetch(uids[i:end])
		if err != nil {
			return newCount, err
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
			if err := s.Store.UpsertMessage(m); err == nil {
				newCount++
			}
			if fm.UID > maxUID {
				maxUID = fm.UID
			}
		}
	}

	s.reconcileFolder(c, acct, f)
	if err := s.Store.UpdateFolderSyncState(acct.ID, f.Name, maxUID, info.UIDValidity); err != nil {
		return newCount, err
	}
	return newCount, nil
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
func (s *Service) MarkSeen(messageID int64, seen bool) error {
	m, err := s.Store.GetMessage(messageID)
	if err != nil {
		return err
	}
	acct, err := s.Store.GetAccount(m.AccountID)
	if err != nil {
		return err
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

// RunSyncLoop syncs accounts on their own polling intervals (per-account
// SyncIntervalMin from settings; defaultInterval applies when an account
// has none). Ticks once a minute and syncs whatever is due.
func (s *Service) RunSyncLoop(ctx context.Context, defaultInterval time.Duration) {
	s.SyncAll()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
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
