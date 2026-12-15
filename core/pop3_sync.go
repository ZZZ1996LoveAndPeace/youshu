package core

import (
	"fmt"
	"log"
	"time"
)

// POP3 incremental sync (v0.6).
//
// Dedup key is the server UIDL, remembered in pop3_uidls even after
// the local copy is deleted, so downloaded mail is never re-fetched.
// History range applies on first contact: "new" baselines all
// existing UIDLs without downloading; 30d/90d filter by message date
// (TOP headers when the server supports it, else download-then-check).
// Filtered/baselined UIDLs are recorded as not-downloaded; widening
// the range later forgets exactly those, so older mail backfills
// while downloaded mail (even locally deleted) never resurrects.
// Default delete policy never touches the server copy; the explicit
// after_download policy DELEs only messages stored locally in this
// session, committed by the final QUIT.

func (s *Service) syncPOP3Account(acct *Account, initial bool) error {
	if err := s.Store.EnsureLocalFolders(acct.ID); err != nil {
		return err
	}
	c, err := s.connectPOP3(acct)
	if err != nil {
		return err
	}
	// QUIT commits any DELE marks; on error paths we still QUIT only
	// when deletions were intended and downloads succeeded — the
	// success flag below decides. Dropping the connection cancels.
	committed := false
	defer func() {
		if committed {
			c.Quit()
		} else {
			c.Close()
		}
	}()

	items, err := c.UIDL()
	if err != nil {
		return err
	}
	seen, err := s.Store.POP3SeenUIDLs(acct.ID)
	if err != nil {
		return err
	}
	sizes := c.Sizes()

	// "Only new mail" on first contact: baseline everything already
	// on the server, download nothing.
	if initial && acct.HistoryRange == HistoryNew && len(seen) == 0 {
		for _, it := range items {
			s.Store.RecordPOP3UIDL(acct.ID, it.UIDL)
		}
		committed = true
		return s.finishPOP3Sync(acct, nil, initial)
	}

	since, hasSince := acct.HistoryRange.Since(acct.CreatedAt)
	if acct.HistoryRange == HistoryNew {
		// After baselining, anything unknown is new by definition;
		// no date filter (a delayed old message still counts).
		hasSince = false
	}
	var newMsgs []*Message
	for _, it := range items {
		if seen[it.UIDL] {
			continue
		}
		// History filter via headers when possible, to avoid
		// downloading years of mail just to discard it.
		if hasSince {
			if hdr, err := c.Top(it.Num); err == nil {
				if hm, err := ParseMessage(hdr); err == nil && !hm.Date.IsZero() && hm.Date.Before(since) {
					s.Store.RecordPOP3UIDL(acct.ID, it.UIDL)
					continue
				}
			}
			// TOP unsupported/failed: fall through to RETR + check.
		}
		raw, err := c.Retrieve(it.Num)
		if err != nil {
			return fmt.Errorf("下载邮件失败（UIDL %s）: %w", it.UIDL, err)
		}
		m, err := ParseMessage(raw)
		if err != nil {
			// Unparseable mail: remember the UIDL so we don't retry
			// it forever, but never delete the server copy.
			log.Printf("pop3 %s: skip unparseable UIDL %s: %v", acct.Email, it.UIDL, err)
			s.Store.RecordPOP3UIDLDownloaded(acct.ID, it.UIDL)
			continue
		}
		if hasSince && !m.Date.IsZero() && m.Date.Before(since) {
			s.Store.RecordPOP3UIDL(acct.ID, it.UIDL)
			continue
		}
		if m.Date.IsZero() {
			m.Date = time.Now()
		}
		// Already have it (e.g. account switched IMAP→POP3): dedup
		// by Message-ID, just remember the UIDL.
		if s.Store.MessageIDExists(acct.ID, m.MessageID) {
			s.Store.RecordPOP3UIDLDownloaded(acct.ID, it.UIDL)
			continue
		}
		m.AccountID = acct.ID
		m.Folder = "INBOX"
		m.UID = s.Store.NextLocalUID(acct.ID, "INBOX")
		m.POP3UIDL = it.UIDL
		m.Seen = false
		if size, ok := sizes[it.Num]; ok {
			m.Size = size
		} else {
			m.Size = len(raw)
		}
		if err := s.Store.UpsertMessage(m); err != nil {
			return err
		}
		if err := s.Store.RecordPOP3UIDLDownloaded(acct.ID, it.UIDL); err != nil {
			return err
		}
		newMsgs = append(newMsgs, m)
		if acct.POP3DeletePolicy == POP3DeleteAfterDownload {
			// Only after the local copy is safely stored. Takes
			// effect on QUIT at the end of this session.
			if err := c.Delete(it.Num); err != nil {
				log.Printf("pop3 %s: DELE %d failed: %v", acct.Email, it.Num, err)
			}
		}
	}
	committed = true
	return s.finishPOP3Sync(acct, newMsgs, initial)
}

func (s *Service) finishPOP3Sync(acct *Account, newMsgs []*Message, initial bool) error {
	// Mirror INBOX state to the account row (last_sync_at etc.).
	maxUID := s.Store.NextLocalUID(acct.ID, "INBOX") - 1
	if err := s.Store.UpdateFolderSyncState(acct.ID, "INBOX", maxUID, 0); err != nil {
		return err
	}
	if !initial {
		if acct.HistoryBackfill {
			// Backfilled history (dated before the account was
			// added) is an import, not new mail: no rules/notify.
			fresh := newMsgs[:0]
			for _, m := range newMsgs {
				if !m.Date.Before(acct.CreatedAt) {
					fresh = append(fresh, m)
				}
			}
			newMsgs = fresh
		}
		s.emitNewMail(acct, s.ApplyRulesToNewMail(acct, newMsgs))
	}
	return nil
}

// pop3RetrieveRaw re-downloads a message by UIDL (attachment fetch
// for POP3 mail whose bytes were not cached). Read-only: no DELE.
func (s *Service) pop3RetrieveRaw(acct *Account, uidl string) ([]byte, error) {
	if uidl == "" {
		return nil, fmt.Errorf("该邮件没有 POP3 UIDL，无法从服务器回拉")
	}
	c, err := s.connectPOP3(acct)
	if err != nil {
		return nil, err
	}
	defer c.Quit()
	items, err := c.UIDL()
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		if it.UIDL == uidl {
			return c.Retrieve(it.Num)
		}
	}
	return nil, fmt.Errorf("服务器上已找不到这封邮件（可能已被其他客户端删除）")
}
