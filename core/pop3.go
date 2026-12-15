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

// Minimal POP3 client (RFC 1939 + UIDL/TOP/STLS) for receiving mail
// from providers/accounts where IMAP is unavailable or unwanted.
//
// Safety defaults: sync is read-only — the server copy is only ever
// deleted when the account's POP3DeletePolicy is explicitly
// after_download (DELE after successful local store; deletions take
// effect on QUIT, so a dropped connection deletes nothing).
// Read/star/move state for POP3 accounts is local-only: POP3 has no
// flags or folders to sync back to.
type POP3Client struct {
	conn net.Conn
	r    *bufio.Reader
}

// DialPOP3 connects with the given security: "ssl" (implicit TLS,
// port 995), "starttls" (plain then STLS upgrade), "none" (plain;
// local/test servers only — credentials would cross in clear text).
func DialPOP3(host string, port int, security string) (*POP3Client, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	d := &net.Dialer{Timeout: 20 * time.Second}
	var conn net.Conn
	var err error
	if security == "ssl" || security == "" {
		conn, err = tls.DialWithDialer(d, "tcp", addr,
			&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	} else {
		conn, err = d.Dial("tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", addr, err)
	}
	c := &POP3Client{conn: conn, r: bufio.NewReader(conn)}
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	// Wait for the +OK greeting before sending anything (same
	// discipline as the QQ IMAP greeting quirk).
	if _, err := c.readStatus(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("read greeting: %w", err)
	}
	if security == "starttls" {
		if _, err := c.cmd("STLS"); err != nil {
			conn.Close()
			return nil, fmt.Errorf("STLS: %w", err)
		}
		tlsConn := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
		if err := tlsConn.Handshake(); err != nil {
			conn.Close()
			return nil, fmt.Errorf("STLS handshake: %w", err)
		}
		c.conn = tlsConn
		c.r = bufio.NewReader(tlsConn)
	}
	return c, nil
}

// readStatus reads one status line; +OK returns the rest, -ERR errors.
func (c *POP3Client) readStatus() (string, error) {
	line, err := c.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if strings.HasPrefix(line, "+OK") {
		return strings.TrimSpace(strings.TrimPrefix(line, "+OK")), nil
	}
	return "", fmt.Errorf("pop3 %s", line)
}

func (c *POP3Client) cmd(format string, args ...any) (string, error) {
	c.conn.SetDeadline(time.Now().Add(60 * time.Second))
	if _, err := fmt.Fprintf(c.conn, format+"\r\n", args...); err != nil {
		return "", err
	}
	return c.readStatus()
}

// readMultiline reads a dot-terminated block, undoing dot-stuffing.
func (c *POP3Client) readMultiline() ([]byte, error) {
	var b strings.Builder
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if line == ".\r\n" || line == ".\n" {
			break
		}
		// Dot-stuffing: a leading ".." is one literal dot.
		line = strings.TrimPrefix(line, ".")
		b.WriteString(line)
		if b.Len() > 64<<20 {
			return nil, fmt.Errorf("pop3 message too large")
		}
	}
	return []byte(b.String()), nil
}

// Login authenticates with USER/PASS (auth code / app password).
func (c *POP3Client) Login(email, authCode string) error {
	if _, err := c.cmd("USER %s", email); err != nil {
		return fmt.Errorf("pop3 user rejected: %w", err)
	}
	if _, err := c.cmd("PASS %s", authCode); err != nil {
		return fmt.Errorf("login failed (check auth code / app password, and that POP3 service is enabled): %w", err)
	}
	return nil
}

// UIDLItem is one mailbox entry: message number + unique-id listing.
type UIDLItem struct {
	Num  int
	UIDL string
	Size int // from LIST when available, else 0
}

// UIDL lists all messages' unique IDs (the incremental-sync key).
func (c *POP3Client) UIDL() ([]UIDLItem, error) {
	if _, err := c.cmd("UIDL"); err != nil {
		return nil, fmt.Errorf("UIDL unsupported by server: %w", err)
	}
	raw, err := c.readMultiline()
	if err != nil {
		return nil, err
	}
	var out []UIDLItem
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		num, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		out = append(out, UIDLItem{Num: num, UIDL: fields[1]})
	}
	return out, nil
}

// Sizes returns message sizes by number (LIST), best-effort.
func (c *POP3Client) Sizes() map[int]int {
	out := map[int]int{}
	if _, err := c.cmd("LIST"); err != nil {
		return out
	}
	raw, err := c.readMultiline()
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		num, err1 := strconv.Atoi(fields[0])
		size, err2 := strconv.Atoi(fields[1])
		if err1 == nil && err2 == nil {
			out[num] = size
		}
	}
	return out
}

// Retrieve downloads one full message (RETR). In read-only mode this
// does not delete or mark anything on the server.
func (c *POP3Client) Retrieve(num int) ([]byte, error) {
	if _, err := c.cmd("RETR %d", num); err != nil {
		return nil, err
	}
	return c.readMultiline()
}

// Top fetches headers only (TOP num 0), for history-range filtering
// without downloading whole messages. Not all servers support TOP.
func (c *POP3Client) Top(num int) ([]byte, error) {
	if _, err := c.cmd("TOP %d 0", num); err != nil {
		return nil, err
	}
	return c.readMultiline()
}

// Delete marks a message for deletion (DELE). It only takes effect
// when the session ends with QUIT; dropping the connection first
// cancels all pending deletions.
func (c *POP3Client) Delete(num int) error {
	_, err := c.cmd("DELE %d", num)
	return err
}

// Quit ends the session cleanly, committing any DELE marks.
func (c *POP3Client) Quit() {
	c.conn.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(c.conn, "QUIT\r\n")
	c.readStatus()
	c.conn.Close()
}

// Close drops the connection without QUIT, cancelling DELE marks.
func (c *POP3Client) Close() { c.conn.Close() }
