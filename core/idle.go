package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"strings"
	"sync"
	"time"
)

// IMAP IDLE real-time listening (v0.6).
//
// One long-lived connection per IMAP account with IDLE enabled,
// SELECTed on INBOX. Server pushes (EXISTS etc.) trigger an immediate
// incremental INBOX sync on that same connection; the regular
// per-account polling loop keeps running for other folders and flag
// reconciliation, and the per-account sync gate prevents duplicate
// concurrent syncs. IDLE is re-issued every 29 minutes (servers drop
// idle connections around 30), disconnects reconnect with exponential
// backoff, and servers without the IDLE capability fall back to
// polling. Provider quirks (QQ greeting wait, 163 ID command) are
// inherited from connect()/Login.

var (
	idleRefreshInterval  = 29 * time.Minute
	idleBackoffBase      = 5 * time.Second
	idleBackoffMax       = 5 * time.Minute
	idleUnsupportedRetry = 30 * time.Minute
)

// Sync modes shown in the UI nav / diagnostics.
const (
	SyncModeIdle           = "idle"            // IDLE connected, real-time
	SyncModeIdleConnecting = "idle-connecting" // establishing IDLE
	SyncModeIdleBackoff    = "idle-backoff"    // reconnecting; polling covers meanwhile
	SyncModePolling        = "polling"         // IMAP polling only
	SyncModePOP3           = "pop3"            // POP3 polling, local-only organize
)

// AccountSyncStatus is the live sync state of one account.
type AccountSyncStatus struct {
	AccountID     int64      `json:"account_id"`
	Email         string     `json:"email"`
	Protocol      string     `json:"protocol"`
	Mode          string     `json:"mode"`
	IdleEnabled   bool       `json:"idle_enabled"`
	IdleConnected bool       `json:"idle_connected"`
	Detail        string     `json:"detail,omitempty"`
	LastNewMailAt *time.Time `json:"last_new_mail_at,omitempty"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// Label is the Chinese UI label for the mode.
func (st AccountSyncStatus) Label() string {
	switch st.Mode {
	case SyncModeIdle:
		return "实时监听中"
	case SyncModeIdleConnecting:
		return "实时连接中"
	case SyncModeIdleBackoff:
		return "实时重连中（轮询兜底）"
	case SyncModePOP3:
		return "POP3 轮询"
	default:
		return "轮询"
	}
}

// IdleWait enters IMAP IDLE (RFC 2177) on the selected mailbox and
// waits up to timeout for a server push (EXISTS/RECENT/EXPUNGE/FETCH
// flag change). It always leaves IDLE cleanly with DONE before
// returning, so the connection stays usable for commands.
//
// event=true: mailbox changed (new mail likely). event=false: plain
// timeout, caller re-enters IDLE to stay under the server idle limit.
// A server refusing IDLE (tagged NO/BAD) returns an error.
func (c *IMAPClient) IdleWait(timeout time.Duration) (event bool, err error) {
	c.tag++
	tag := fmt.Sprintf("A%04d", c.tag)
	c.conn.SetDeadline(time.Now().Add(30 * time.Second))
	if _, err := fmt.Fprintf(c.conn, "%s IDLE\r\n", tag); err != nil {
		return false, err
	}
	// Expect the continuation request "+ idling".
	for {
		l, err := c.readLine()
		if err != nil {
			return false, err
		}
		if strings.HasPrefix(l, "+") {
			break
		}
		if strings.HasPrefix(l, tag+" ") {
			return false, fmt.Errorf("imap IDLE refused: %s",
				strings.TrimSpace(strings.TrimPrefix(l, tag+" ")))
		}
		if strings.HasPrefix(l, "* BYE") {
			return false, fmt.Errorf("imap server closed connection: %s", strings.TrimSpace(l))
		}
		if isIdleEvent(l) {
			event = true
		}
		c.noteCaps(l)
	}
	if event {
		if err := c.idleDone(tag); err != nil {
			return false, err
		}
		return true, nil
	}
	c.conn.SetDeadline(time.Now().Add(timeout))
	for {
		l, err := c.readLine()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				if derr := c.idleDone(tag); derr != nil {
					return false, derr
				}
				return false, nil
			}
			return false, err
		}
		if strings.HasPrefix(l, "* BYE") {
			return false, fmt.Errorf("imap server closed connection: %s", strings.TrimSpace(l))
		}
		if strings.HasPrefix(l, tag+" ") {
			// Server ended IDLE on its own (some do after a while).
			status := strings.Fields(l)
			if len(status) >= 2 && status[1] == "OK" {
				return event, nil
			}
			return false, fmt.Errorf("imap %s", strings.TrimSpace(strings.TrimPrefix(l, tag+" ")))
		}
		c.noteCaps(l)
		if isIdleEvent(l) {
			if err := c.idleDone(tag); err != nil {
				return false, err
			}
			return true, nil
		}
		// "* OK Still here" keepalives: keep waiting; the absolute
		// deadline above still bounds this IDLE cycle.
	}
}

// idleDone sends DONE and drains until the tagged IDLE response.
func (c *IMAPClient) idleDone(tag string) error {
	c.conn.SetDeadline(time.Now().Add(30 * time.Second))
	if _, err := io.WriteString(c.conn, "DONE\r\n"); err != nil {
		return err
	}
	for {
		l, err := c.readLine()
		if err != nil {
			return err
		}
		if strings.HasPrefix(l, tag+" ") {
			status := strings.Fields(l)
			if len(status) >= 2 && status[1] == "OK" {
				return nil
			}
			return fmt.Errorf("imap %s", strings.TrimSpace(strings.TrimPrefix(l, tag+" ")))
		}
		c.noteCaps(l)
	}
}

func isIdleEvent(line string) bool {
	if !strings.HasPrefix(line, "* ") {
		return false
	}
	for _, kw := range []string{" EXISTS", " RECENT", " EXPUNGE", " FETCH "} {
		if strings.Contains(line, kw) {
			return true
		}
	}
	return false
}

// --- IDLE worker manager ---

type idleWorker struct {
	fingerprint string
	cancel      context.CancelFunc
	done        chan struct{}
	mu          sync.Mutex
	client      *IMAPClient
}

func (w *idleWorker) setClient(c *IMAPClient) {
	w.mu.Lock()
	w.client = c
	w.mu.Unlock()
}

// stop cancels the worker and force-closes its connection so a
// blocked IdleWait returns immediately.
func (w *idleWorker) stop() {
	w.cancel()
	w.mu.Lock()
	if w.client != nil {
		w.client.conn.Close()
	}
	w.mu.Unlock()
	<-w.done
}

func (s *Service) idleFingerprint(acct *Account) string {
	code, _ := s.Store.AccountAuthCode(acct.ID)
	sum := sha256.Sum256([]byte(code))
	return strings.Join([]string{
		acct.Email, acct.Protocol, acct.IMAPHost,
		fmt.Sprint(acct.IMAPPort), hex.EncodeToString(sum[:8]),
	}, "|")
}

// StartIdleManager starts IDLE workers for eligible accounts and
// keeps them reconciled until ctx is cancelled. Called by
// RunSyncLoop; safe to call again (re-reconciles).
func (s *Service) StartIdleManager(ctx context.Context) {
	s.idleMu.Lock()
	s.idleCtx = ctx
	s.idleMu.Unlock()
	s.RefreshIdleWorkers()
}

// RefreshIdleWorkers reconciles IDLE workers with the current
// account list (add/edit/delete/toggle take effect immediately).
// No-op until StartIdleManager has run.
func (s *Service) RefreshIdleWorkers() {
	s.idleMu.Lock()
	ctx := s.idleCtx
	s.idleMu.Unlock()
	if ctx == nil {
		return
	}
	accounts, err := s.Store.ListAccounts()
	if err != nil {
		return
	}
	desired := map[int64]string{}
	for _, a := range accounts {
		if a.Protocol == ProtocolIMAP && a.IdleEnabled {
			desired[a.ID] = s.idleFingerprint(a)
		}
	}
	s.idleMu.Lock()
	if s.idleWorkers == nil {
		s.idleWorkers = map[int64]*idleWorker{}
	}
	var toStop []*idleWorker
	for id, w := range s.idleWorkers {
		if fp, ok := desired[id]; !ok || fp != w.fingerprint {
			toStop = append(toStop, w)
			delete(s.idleWorkers, id)
			s.clearStatusLocked(id)
		}
	}
	s.idleMu.Unlock()
	for _, w := range toStop {
		w.stop()
	}
	for _, a := range accounts {
		fp, ok := desired[a.ID]
		if !ok {
			continue
		}
		s.idleMu.Lock()
		_, running := s.idleWorkers[a.ID]
		if !running {
			wctx, cancel := context.WithCancel(ctx)
			w := &idleWorker{fingerprint: fp, cancel: cancel, done: make(chan struct{})}
			s.idleWorkers[a.ID] = w
			go s.idleRun(wctx, w, a.ID)
		}
		s.idleMu.Unlock()
	}
}

// StopIdleWorkers stops all IDLE workers (shutdown/tests).
func (s *Service) StopIdleWorkers() {
	s.idleMu.Lock()
	workers := s.idleWorkers
	s.idleWorkers = map[int64]*idleWorker{}
	s.idleCtx = nil
	s.idleMu.Unlock()
	for _, w := range workers {
		w.stop()
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// idleRun is one account's IDLE connection lifecycle:
// connect → capability check → catch-up INBOX sync → IDLE loop,
// with exponential-backoff reconnect on any failure.
func (s *Service) idleRun(ctx context.Context, w *idleWorker, accountID int64) {
	defer close(w.done)
	backoff := idleBackoffBase
	for ctx.Err() == nil {
		acct, err := s.Store.GetAccount(accountID)
		if err != nil || acct.Protocol != ProtocolIMAP || !acct.IdleEnabled {
			return
		}
		s.setStatus(acct, SyncModeIdleConnecting, "", false)
		c, err := s.connect(acct)
		if err != nil {
			s.setStatus(acct, SyncModeIdleBackoff, err.Error(), false)
			log.Printf("idle %s: connect: %v (retry in %s)", acct.Email, err, backoff)
			if !sleepCtx(ctx, jitter(backoff)) {
				return
			}
			backoff = min(backoff*2, idleBackoffMax)
			continue
		}
		w.setClient(c)
		if !c.HasCap("IDLE") {
			// Capability fallback: polling covers this account.
			s.setStatus(acct, SyncModePolling, "服务器不支持 IDLE，已回退轮询", false)
			log.Printf("idle %s: server has no IDLE capability, polling fallback", acct.Email)
			c.Close()
			w.setClient(nil)
			if !sleepCtx(ctx, idleUnsupportedRetry) {
				return
			}
			continue
		}
		// Catch up on anything that arrived while disconnected,
		// then enter the IDLE loop on this connection.
		if err := s.syncInboxOnClient(c, acct); err != nil {
			s.setStatus(acct, SyncModeIdleBackoff, err.Error(), false)
			log.Printf("idle %s: catch-up sync: %v", acct.Email, err)
			c.conn.Close()
			w.setClient(nil)
			if !sleepCtx(ctx, jitter(backoff)) {
				return
			}
			backoff = min(backoff*2, idleBackoffMax)
			continue
		}
		backoff = idleBackoffBase
		s.setStatus(acct, SyncModeIdle, "", true)
		log.Printf("idle %s: listening on INBOX", acct.Email)
		for ctx.Err() == nil {
			event, err := c.IdleWait(idleRefreshInterval)
			if ctx.Err() != nil {
				c.conn.Close()
				return
			}
			if err != nil {
				s.setStatus(acct, SyncModeIdleBackoff, err.Error(), false)
				log.Printf("idle %s: %v (reconnect in %s)", acct.Email, err, backoff)
				break
			}
			s.setStatus(acct, SyncModeIdle, "", true)
			if !event {
				continue // 29min refresh: re-enter IDLE
			}
			fresh, err := s.Store.GetAccount(accountID)
			if err != nil {
				break
			}
			if err := s.syncInboxOnClient(c, fresh); err != nil {
				s.setStatus(acct, SyncModeIdleBackoff, err.Error(), false)
				log.Printf("idle %s: sync after event: %v", acct.Email, err)
				break
			}
		}
		c.conn.Close()
		w.setClient(nil)
		if ctx.Err() != nil {
			return
		}
		if !sleepCtx(ctx, jitter(backoff)) {
			return
		}
		backoff = min(backoff*2, idleBackoffMax)
	}
}

func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	return d + time.Duration(rand.Int63n(int64(d/5)+1))
}

// --- sync status bookkeeping ---

func (s *Service) setStatus(acct *Account, mode, detail string, connected bool) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if s.statuses == nil {
		s.statuses = map[int64]*AccountSyncStatus{}
	}
	st := s.statuses[acct.ID]
	if st == nil {
		st = &AccountSyncStatus{AccountID: acct.ID}
		s.statuses[acct.ID] = st
	}
	st.Email = acct.Email
	st.Protocol = acct.Protocol
	st.Mode = mode
	st.IdleEnabled = acct.IdleEnabled
	st.IdleConnected = connected
	st.Detail = detail
	if acct.LastNewMailAt != nil {
		st.LastNewMailAt = acct.LastNewMailAt
	}
	st.UpdatedAt = time.Now()
}

// clearStatusLocked drops a status entry; caller holds idleMu.
// (statusMu is separate; take it here to keep lock order idle→status
// consistent everywhere.)
func (s *Service) clearStatusLocked(accountID int64) {
	s.statusMu.Lock()
	delete(s.statuses, accountID)
	s.statusMu.Unlock()
}

func (s *Service) setLastNewMail(accountID int64, at time.Time) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if st := s.statuses[accountID]; st != nil {
		st.LastNewMailAt = &at
		st.UpdatedAt = at
	}
}

// SyncStatusFor returns the live status for one account, deriving
// polling/pop3 modes when no IDLE worker has reported.
func (s *Service) SyncStatusFor(acct *Account) AccountSyncStatus {
	s.statusMu.Lock()
	st, ok := s.statuses[acct.ID]
	var out AccountSyncStatus
	if ok {
		out = *st
	}
	s.statusMu.Unlock()
	if ok && acct.Protocol == ProtocolIMAP && acct.IdleEnabled {
		out.Email = acct.Email
		out.Protocol = acct.Protocol
		out.IdleEnabled = acct.IdleEnabled
		if acct.LastNewMailAt != nil && (out.LastNewMailAt == nil || acct.LastNewMailAt.After(*out.LastNewMailAt)) {
			out.LastNewMailAt = acct.LastNewMailAt
		}
		return out
	}
	mode := SyncModePolling
	if acct.IsPOP3() {
		mode = SyncModePOP3
	} else if acct.IdleEnabled {
		mode = SyncModeIdleConnecting
	}
	return AccountSyncStatus{
		AccountID: acct.ID, Email: acct.Email, Protocol: acct.Protocol,
		Mode: mode, IdleEnabled: acct.IdleEnabled,
		LastNewMailAt: acct.LastNewMailAt, UpdatedAt: time.Now(),
	}
}

// AccountStatuses returns live statuses keyed by account ID.
func (s *Service) AccountStatuses() map[int64]AccountSyncStatus {
	accounts, err := s.Store.ListAccounts()
	if err != nil {
		return map[int64]AccountSyncStatus{}
	}
	out := make(map[int64]AccountSyncStatus, len(accounts))
	for _, a := range accounts {
		out[a.ID] = s.SyncStatusFor(a)
	}
	return out
}
