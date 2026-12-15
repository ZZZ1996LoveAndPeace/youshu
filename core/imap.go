package core

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// Minimal IMAP4rev1 client (TLS only) covering what YouShu needs:
// LOGIN, ID, SELECT, UID SEARCH, UID FETCH, UID STORE, LOGOUT.
//
// Provider quirks handled here:
//   - QQ Mail: the server greeting arrives ~45ms after the TLS handshake
//     and any command sent before the greeting is silently dropped.
//     We therefore always wait for the "* OK" greeting before LOGIN.
//   - NetEase 163: after LOGIN we send the RFC 2971 ID command,
//     otherwise SELECT fails with "Unsafe Login".
type IMAPClient struct {
	conn net.Conn
	r    *bufio.Reader
	tag  int
}

func DialIMAP(host string, port int) (*IMAPClient, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	d := &net.Dialer{Timeout: 20 * time.Second}
	conn, err := tls.DialWithDialer(d, "tcp", addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", addr, err)
	}
	c := &IMAPClient{conn: conn, r: bufio.NewReader(conn)}
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	// Wait for greeting BEFORE sending anything (QQ Mail quirk).
	line, err := c.readLine()
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("read greeting: %w", err)
	}
	if !strings.HasPrefix(line, "* OK") && !strings.HasPrefix(line, "* PREAUTH") {
		conn.Close()
		return nil, fmt.Errorf("unexpected greeting: %s", strings.TrimSpace(line))
	}
	return c, nil
}

func (c *IMAPClient) Close() {
	c.cmd("LOGOUT")
	c.conn.Close()
}

func (c *IMAPClient) readLine() (string, error) {
	return c.r.ReadString('\n')
}

func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

// cmd sends a tagged command and collects untagged lines until the tagged
// response. Literal strings ({n} at end of line) are returned as raw blocks
// appended to the line, separated by \x00LITERAL\x00 markers handled by caller
// via fetchRaw; here literals are inlined for simplicity in FETCH parsing.
func (c *IMAPClient) cmd(format string, args ...any) (untagged []string, err error) {
	c.tag++
	tag := fmt.Sprintf("A%04d", c.tag)
	line := tag + " " + fmt.Sprintf(format, args...) + "\r\n"
	c.conn.SetDeadline(time.Now().Add(60 * time.Second))
	if _, err := io.WriteString(c.conn, line); err != nil {
		return nil, err
	}
	for {
		l, err := c.readLine()
		if err != nil {
			return untagged, err
		}
		// literal?
		if n, ok := literalSize(l); ok {
			buf := make([]byte, n)
			if _, err := io.ReadFull(c.r, buf); err != nil {
				return untagged, err
			}
			// rest of the line after literal
			rest, err := c.readLine()
			if err != nil {
				return untagged, err
			}
			untagged = append(untagged, strings.TrimRight(l, "\r\n")+"\x00"+string(buf)+"\x00"+rest)
			continue
		}
		if strings.HasPrefix(l, tag+" ") {
			status := strings.Fields(l)
			if len(status) >= 2 && status[1] == "OK" {
				return untagged, nil
			}
			return untagged, fmt.Errorf("imap %s", strings.TrimSpace(strings.TrimPrefix(l, tag+" ")))
		}
		untagged = append(untagged, l)
	}
}

func literalSize(line string) (int, bool) {
	t := strings.TrimRight(line, "\r\n")
	if !strings.HasSuffix(t, "}") {
		return 0, false
	}
	i := strings.LastIndex(t, "{")
	if i < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(t[i+1 : len(t)-1])
	if err != nil || n < 0 || n > 64<<20 {
		return 0, false
	}
	return n, true
}

func (c *IMAPClient) Login(email, authCode string) error {
	_, err := c.cmd("LOGIN %s %s", quote(email), quote(authCode))
	if err != nil {
		return fmt.Errorf("login failed (check auth code / app password): %w", err)
	}
	// RFC 2971 ID — required by NetEase, harmless elsewhere; ignore errors.
	c.cmd(`ID ("name" "YouShu" "version" %s "vendor" "YouShu")`, quote(Version))
	return nil
}

type MailboxInfo struct {
	Exists      int
	UIDValidity uint32
	UIDNext     uint32
}

func (c *IMAPClient) Select(folder string) (*MailboxInfo, error) {
	lines, err := c.cmd("SELECT %s", quote(folder))
	if err != nil {
		return nil, err
	}
	info := &MailboxInfo{}
	for _, l := range lines {
		if strings.Contains(l, " EXISTS") {
			fmt.Sscanf(l, "* %d EXISTS", &info.Exists)
		}
		if i := strings.Index(l, "UIDVALIDITY "); i >= 0 {
			fmt.Sscanf(l[i:], "UIDVALIDITY %d", &info.UIDValidity)
		}
		if i := strings.Index(l, "UIDNEXT "); i >= 0 {
			fmt.Sscanf(l[i:], "UIDNEXT %d", &info.UIDNext)
		}
	}
	return info, nil
}

// UIDSearch runs UID SEARCH with the given criteria, returns UIDs ascending.
func (c *IMAPClient) UIDSearch(criteria string) ([]uint32, error) {
	lines, err := c.cmd("UID SEARCH %s", criteria)
	if err != nil {
		return nil, err
	}
	var uids []uint32
	for _, l := range lines {
		if strings.HasPrefix(l, "* SEARCH") {
			for _, f := range strings.Fields(strings.TrimPrefix(l, "* SEARCH")) {
				if n, err := strconv.ParseUint(f, 10, 32); err == nil {
					uids = append(uids, uint32(n))
				}
			}
		}
	}
	return uids, nil
}

type FetchedMessage struct {
	UID          uint32
	Flags        []string
	Raw          []byte
	Size         int
	InternalDate time.Time
}

// UIDFetch fetches full messages (BODY.PEEK[] so \Seen is not set by reading).
func (c *IMAPClient) UIDFetch(uids []uint32) ([]FetchedMessage, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	set := uidSet(uids)
	lines, err := c.cmd("UID FETCH %s (UID FLAGS INTERNALDATE RFC822.SIZE BODY.PEEK[])", set)
	if err != nil {
		return nil, err
	}
	var out []FetchedMessage
	for _, l := range lines {
		if !strings.Contains(l, " FETCH ") {
			continue
		}
		fm := FetchedMessage{}
		if i := strings.Index(l, "UID "); i >= 0 {
			fmt.Sscanf(l[i:], "UID %d", &fm.UID)
		}
		if i := strings.Index(l, "RFC822.SIZE "); i >= 0 {
			fmt.Sscanf(l[i:], "RFC822.SIZE %d", &fm.Size)
		}
		if i := strings.Index(l, "FLAGS ("); i >= 0 {
			rest := l[i+7:]
			if j := strings.Index(rest, ")"); j >= 0 {
				fm.Flags = strings.Fields(rest[:j])
			}
		}
		head := l
		if i := strings.Index(head, "\x00"); i >= 0 {
			head = head[:i]
		}
		if i := strings.Index(head, `INTERNALDATE "`); i >= 0 {
			rest := head[i+len(`INTERNALDATE "`):]
			if j := strings.Index(rest, `"`); j >= 0 {
				fm.InternalDate = ParseInternalDate(rest[:j])
			}
		}
		parts := strings.Split(l, "\x00")
		if len(parts) >= 2 {
			fm.Raw = []byte(parts[1])
		}
		if fm.UID > 0 {
			out = append(out, fm)
		}
	}
	return out, nil
}

// UIDFetchFlags returns uid -> seen for flag reconciliation.
func (c *IMAPClient) UIDFetchFlags(uids []uint32) (map[uint32]bool, error) {
	out := map[uint32]bool{}
	if len(uids) == 0 {
		return out, nil
	}
	lines, err := c.cmd("UID FETCH %s (UID FLAGS)", uidSet(uids))
	if err != nil {
		return out, err
	}
	for _, l := range lines {
		if !strings.Contains(l, " FETCH ") {
			continue
		}
		var uid uint32
		if i := strings.Index(l, "UID "); i >= 0 {
			fmt.Sscanf(l[i:], "UID %d", &uid)
		}
		if uid > 0 {
			out[uid] = strings.Contains(l, `\Seen`)
		}
	}
	return out, nil
}

func (c *IMAPClient) UIDStoreSeen(uid uint32, seen bool) error {
	op := "-FLAGS"
	if seen {
		op = "+FLAGS"
	}
	_, err := c.cmd(`UID STORE %d %s (\Seen)`, uid, op)
	return err
}

// ListFolders returns mailbox names with their flags (for finding the
// \Sent special-use folder).
func (c *IMAPClient) ListFolders() (map[string]string, error) {
	lines, err := c.cmd(`LIST "" "*"`)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, l := range lines {
		// * LIST (\HasNoChildren \Sent) "/" "Sent Messages"
		i := strings.Index(l, "(")
		j := strings.Index(l, ")")
		if i < 0 || j < 0 {
			continue
		}
		flags := l[i+1 : j]
		rest := strings.TrimSpace(l[j+1:])
		// rest: "<delim>" "<name>"  (delim may be NIL)
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		name := strings.Trim(fields[len(fields)-1], `"`)
		// Quoted name containing spaces: take last quoted string.
		if k := strings.LastIndex(rest, `"`); k > 0 {
			if k2 := strings.LastIndex(rest[:k], `"`); k2 >= 0 {
				name = rest[k2+1 : k]
			}
		}
		if name != "" {
			out[name] = flags
		}
	}
	return out, nil
}

// Append uploads a raw message to a folder (used for the Sent copy).
func (c *IMAPClient) Append(folder string, raw []byte) error {
	c.tag++
	tag := fmt.Sprintf("A%04d", c.tag)
	c.conn.SetDeadline(time.Now().Add(60 * time.Second))
	if _, err := fmt.Fprintf(c.conn, "%s APPEND %s (\\Seen) {%d}\r\n", tag, quote(folder), len(raw)); err != nil {
		return err
	}
	// Wait for continuation.
	for {
		l, err := c.readLine()
		if err != nil {
			return err
		}
		if strings.HasPrefix(l, "+") {
			break
		}
		if strings.HasPrefix(l, tag+" ") {
			return fmt.Errorf("imap %s", strings.TrimSpace(strings.TrimPrefix(l, tag+" ")))
		}
	}
	if _, err := c.conn.Write(raw); err != nil {
		return err
	}
	if _, err := io.WriteString(c.conn, "\r\n"); err != nil {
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
	}
}

func uidSet(uids []uint32) string {
	parts := make([]string, len(uids))
	for i, u := range uids {
		parts[i] = strconv.FormatUint(uint64(u), 10)
	}
	return strings.Join(parts, ",")
}

// ParseInternalDate parses an IMAP INTERNALDATE value
// (e.g. "15-Dec-2026 09:33:00 +0800"); zero time on failure.
func ParseInternalDate(s string) time.Time {
	for _, layout := range []string{"02-Jan-2006 15:04:05 -0700", "2-Jan-2006 15:04:05 -0700"} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return t
		}
	}
	return time.Time{}
}
