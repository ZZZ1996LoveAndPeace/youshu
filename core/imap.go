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
	caps map[string]bool
}

// HasCap reports a server capability (from greeting / CAPABILITY).
func (c *IMAPClient) HasCap(cap string) bool { return c.caps[strings.ToUpper(cap)] }

func (c *IMAPClient) noteCaps(line string) {
	i := strings.Index(line, "[CAPABILITY ")
	if i < 0 {
		return
	}
	rest := line[i+len("[CAPABILITY "):]
	if j := strings.Index(rest, "]"); j >= 0 {
		rest = rest[:j]
	}
	if c.caps == nil {
		c.caps = map[string]bool{}
	}
	for _, f := range strings.Fields(rest) {
		c.caps[strings.ToUpper(f)] = true
	}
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
	c.noteCaps(line)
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
		c.noteCaps(l)
		if strings.HasPrefix(l, tag+" ") {
			status := strings.Fields(l)
			if len(status) >= 2 && status[1] == "OK" {
				// Keep the tagged line last: COPYUID etc. live there.
				return append(untagged, l), nil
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
	// Refresh capabilities post-login (MOVE / UIDPLUS gate organize ops).
	if lines, err := c.cmd("CAPABILITY"); err == nil {
		for _, l := range lines {
			if strings.HasPrefix(l, "* CAPABILITY") {
				if c.caps == nil {
					c.caps = map[string]bool{}
				}
				for _, f := range strings.Fields(strings.TrimPrefix(l, "* CAPABILITY")) {
					c.caps[strings.ToUpper(f)] = true
				}
			}
		}
	}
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

// MessageFlags is the reconciled flag state of one message.
type MessageFlags struct {
	Seen    bool
	Flagged bool
	Deleted bool
}

// UIDFetchFlags returns uid -> flags for flag reconciliation.
// UIDs absent from the result no longer exist in the folder
// (expunged or moved away by another client).
func (c *IMAPClient) UIDFetchFlags(uids []uint32) (map[uint32]MessageFlags, error) {
	out := map[uint32]MessageFlags{}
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
			out[uid] = MessageFlags{
				Seen:    strings.Contains(l, `\Seen`),
				Flagged: strings.Contains(l, `\Flagged`),
				Deleted: strings.Contains(l, `\Deleted`),
			}
		}
	}
	return out, nil
}

// UIDStoreFlags adds/removes one flag (e.g. \Seen, \Flagged, \Deleted)
// for a set of UIDs in the selected folder.
func (c *IMAPClient) UIDStoreFlags(uids []uint32, flag string, add bool) error {
	if len(uids) == 0 {
		return nil
	}
	op := "-FLAGS.SILENT"
	if add {
		op = "+FLAGS.SILENT"
	}
	_, err := c.cmd(`UID STORE %s %s (%s)`, uidSet(uids), op, flag)
	if err != nil {
		// Some servers reject .SILENT; retry plain.
		op = strings.TrimSuffix(op, ".SILENT")
		_, err = c.cmd(`UID STORE %s %s (%s)`, uidSet(uids), op, flag)
	}
	return err
}

func (c *IMAPClient) UIDStoreSeen(uid uint32, seen bool) error {
	return c.UIDStoreFlags([]uint32{uid}, `\Seen`, seen)
}

// parseCopyUID extracts old->new UID mapping from a tagged
// "OK [COPYUID <validity> <src-set> <dst-set>]" response.
func parseCopyUID(lines []string) map[uint32]uint32 {
	for _, l := range lines {
		i := strings.Index(l, "[COPYUID ")
		if i < 0 {
			continue
		}
		rest := l[i+len("[COPYUID "):]
		if j := strings.Index(rest, "]"); j >= 0 {
			rest = rest[:j]
		}
		fields := strings.Fields(rest)
		if len(fields) != 3 {
			continue
		}
		src := expandUIDSet(fields[1])
		dst := expandUIDSet(fields[2])
		if len(src) == 0 || len(src) != len(dst) {
			continue
		}
		out := map[uint32]uint32{}
		for k := range src {
			out[src[k]] = dst[k]
		}
		return out
	}
	return nil
}

func expandUIDSet(s string) []uint32 {
	var out []uint32
	for _, part := range strings.Split(s, ",") {
		if i := strings.Index(part, ":"); i >= 0 {
			a, err1 := strconv.ParseUint(part[:i], 10, 32)
			b, err2 := strconv.ParseUint(part[i+1:], 10, 32)
			if err1 != nil || err2 != nil {
				return nil
			}
			if a > b {
				a, b = b, a
			}
			for u := a; u <= b; u++ {
				out = append(out, uint32(u))
			}
		} else if n, err := strconv.ParseUint(part, 10, 32); err == nil {
			out = append(out, uint32(n))
		} else {
			return nil
		}
	}
	return out
}

// UIDMove moves messages to dest (RFC 6851). Returns old->new UID
// mapping when the server reports COPYUID (may be nil).
func (c *IMAPClient) UIDMove(uids []uint32, dest string) (map[uint32]uint32, error) {
	lines, err := c.cmd("UID MOVE %s %s", uidSet(uids), quote(dest))
	if err != nil {
		return nil, err
	}
	return parseCopyUID(lines), nil
}

// UIDCopy copies messages to dest; returns old->new UID mapping.
func (c *IMAPClient) UIDCopy(uids []uint32, dest string) (map[uint32]uint32, error) {
	lines, err := c.cmd("UID COPY %s %s", uidSet(uids), quote(dest))
	if err != nil {
		return nil, err
	}
	return parseCopyUID(lines), nil
}

// UIDExpunge permanently removes the given \Deleted messages
// (UIDPLUS). Falls back to plain EXPUNGE, which removes every
// \Deleted message in the selected folder.
func (c *IMAPClient) UIDExpunge(uids []uint32) error {
	if c.HasCap("UIDPLUS") {
		_, err := c.cmd("UID EXPUNGE %s", uidSet(uids))
		return err
	}
	_, err := c.cmd("EXPUNGE")
	return err
}

// CreateFolder creates a mailbox (raw/modified-UTF7 name).
func (c *IMAPClient) CreateFolder(name string) error {
	_, err := c.cmd("CREATE %s", quote(name))
	return err
}

// UIDFetchPart fetches one body section (attachment) without setting
// \Seen. The returned bytes are still transfer-encoded.
func (c *IMAPClient) UIDFetchPart(uid uint32, part string) ([]byte, error) {
	lines, err := c.cmd("UID FETCH %d (BODY.PEEK[%s])", uid, part)
	if err != nil {
		return nil, err
	}
	for _, l := range lines {
		if !strings.Contains(l, " FETCH ") {
			continue
		}
		parts := strings.Split(l, "\x00")
		if len(parts) >= 2 {
			return []byte(parts[1]), nil
		}
	}
	return nil, fmt.Errorf("part %s not returned by server", part)
}

// FolderInfo is one LIST result entry.
type FolderInfo struct {
	Name      string // raw IMAP name (modified UTF-7)
	Delimiter string
	Flags     string
}

// ListFolderInfos returns all mailboxes with delimiter and flags.
func (c *IMAPClient) ListFolderInfos() ([]FolderInfo, error) {
	lines, err := c.cmd(`LIST "" "*"`)
	if err != nil {
		return nil, err
	}
	var out []FolderInfo
	for _, l := range lines {
		// * LIST (\HasNoChildren \Sent) "/" "Sent Messages"
		if !strings.HasPrefix(l, "* LIST ") {
			continue
		}
		i := strings.Index(l, "(")
		j := strings.Index(l, ")")
		if i < 0 || j < 0 {
			continue
		}
		flags := l[i+1 : j]
		rest := strings.TrimSpace(l[j+1:])
		// rest: "<delim>" "<name>"  (delim may be NIL; name may be
		// an atom or a literal already inlined by cmd).
		delim, name := parseListRest(rest)
		if name != "" {
			out = append(out, FolderInfo{Name: name, Delimiter: delim, Flags: flags})
		}
	}
	return out, nil
}

// parseListRest splits the part after the flags list into delimiter
// and mailbox name, handling quoted strings with escapes/spaces.
func parseListRest(rest string) (delim, name string) {
	// Literal-inlined name: ... {n}\x00<name>\x00
	if k := strings.Index(rest, "\x00"); k >= 0 {
		parts := strings.Split(rest, "\x00")
		if len(parts) >= 2 {
			name = parts[1]
		}
		rest = rest[:k]
	}
	var quoted []string
	for i := 0; i < len(rest); i++ {
		if rest[i] != '"' {
			continue
		}
		var b strings.Builder
		for i++; i < len(rest); i++ {
			if rest[i] == '\\' && i+1 < len(rest) {
				i++
				b.WriteByte(rest[i])
				continue
			}
			if rest[i] == '"' {
				break
			}
			b.WriteByte(rest[i])
		}
		quoted = append(quoted, b.String())
	}
	if name != "" {
		if len(quoted) > 0 {
			delim = quoted[0]
		}
		return delim, name
	}
	if len(quoted) >= 2 {
		return quoted[0], quoted[len(quoted)-1]
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", ""
	}
	if len(quoted) == 1 {
		// NIL delimiter + quoted name, or quoted delim + atom name.
		if strings.HasPrefix(rest, "NIL") {
			return "", quoted[0]
		}
		return quoted[0], fields[len(fields)-1]
	}
	return "", fields[len(fields)-1]
}

// ListFolders returns mailbox names with their flags (legacy helper).
func (c *IMAPClient) ListFolders() (map[string]string, error) {
	infos, err := c.ListFolderInfos()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, fi := range infos {
		out[fi.Name] = fi.Flags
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
