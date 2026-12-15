package core

import (
	"context"
	"fmt"
	"log"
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

func (s *Service) connect(acct *Account) (*IMAPClient, error) {
	code, err := s.Store.AccountAuthCode(acct.ID)
	if err != nil {
		return nil, err
	}
	c, err := DialIMAP(acct.IMAPHost, acct.IMAPPort)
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
	info, err := c.Select("INBOX")
	if err != nil {
		return err
	}
	lastUID, validity, _ := s.Store.AccountSyncState(acct.ID)
	if validity != 0 && info.UIDValidity != 0 && validity != info.UIDValidity {
		lastUID = 0 // mailbox rebuilt; resync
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
		return err
	}
	// UID n:* also matches the highest existing UID when none are newer.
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
			return err
		}
		for _, f := range fetched {
			m, err := ParseMessage(f.Raw)
			if err != nil {
				continue
			}
			if m.Date.IsZero() {
				m.Date = f.InternalDate
			}
			m.AccountID = acct.ID
			m.Folder = "INBOX"
			m.UID = f.UID
			m.Size = f.Size
			for _, fl := range f.Flags {
				if fl == `\Seen` {
					m.Seen = true
				}
				if fl == `\Flagged` {
					m.Flagged = true
				}
			}
			if err := s.Store.UpsertMessage(m); err == nil {
				newCount++
			}
			if f.UID > maxUID {
				maxUID = f.UID
			}
		}
	}

	// Reconcile seen flags for the most recent known messages.
	if recent, err := s.Store.ListMessages(ListOptions{AccountID: acct.ID, Limit: 200}); err == nil && len(recent) > 0 {
		known := make([]uint32, 0, len(recent))
		byUID := map[uint32]int64{}
		for _, m := range recent {
			known = append(known, m.UID)
			byUID[m.UID] = m.ID
		}
		if flags, err := c.UIDFetchFlags(known); err == nil {
			for uid, seen := range flags {
				s.Store.SetMessageSeen(byUID[uid], seen)
			}
		}
	}

	if err := s.Store.UpdateSyncState(acct.ID, maxUID, info.UIDValidity, ""); err != nil {
		return err
	}
	if newCount > 0 && s.OnNewMail != nil {
		s.OnNewMail(acct, newCount)
	}
	return nil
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
