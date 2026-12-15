package core

import (
	"bytes"
	"encoding/base64"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

var headerDecoder = &mime.WordDecoder{
	CharsetReader: func(charset string, input io.Reader) (io.Reader, error) {
		return charsetReader(charset, input), nil
	},
}

func charsetReader(charset string, input io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(charset)) {
	case "gbk", "gb2312", "gb18030", "x-gbk", "gb_2312-80", "chinese", "cn-gb", "iso-8859-1", "windows-1252":
		// Legacy CN mail frequently labels GBK content as latin1; GB18030
		// decoding of genuine latin1 text is a tolerable tradeoff here.
		if strings.EqualFold(charset, "iso-8859-1") || strings.EqualFold(charset, "windows-1252") {
			return input
		}
		return transform.NewReader(input, simplifiedchinese.GB18030.NewDecoder())
	default:
		return input
	}
}

func gb18030Decode(s string) string {
	out, err := io.ReadAll(transform.NewReader(strings.NewReader(s), simplifiedchinese.GB18030.NewDecoder()))
	if err != nil {
		return s
	}
	return string(out)
}

// decodeHeader decodes RFC 2047 encoded-words and, for the many CN senders
// that put raw GBK bytes in headers, falls back to GB18030 when the value
// is not valid UTF-8.
func decodeHeader(s string) string {
	if s == "" {
		return ""
	}
	out, err := headerDecoder.DecodeHeader(s)
	if err != nil {
		out = s
	}
	if !utf8.ValidString(out) {
		out = gb18030Decode(out)
	}
	// Some senders double-encode: an encoded-word whose payload is itself
	// GBK bytes labelled UTF-8 yields replacement chars; retry via GB18030
	// on the raw value when that happens.
	if strings.ContainsRune(out, '�') && !utf8.ValidString(s) {
		out = gb18030Decode(s)
	}
	return strings.TrimSpace(out)
}

var dateLayouts = []string{
	time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC822,
	"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04 -0700",
	"2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04 -0700",
	"Mon, 2 Jan 2006 15:04:05 MST", "2 Jan 2006 15:04:05 MST",
	"2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05",
	"2006/01/02 15:04:05", "2006-01-02T15:04:05Z07:00",
}

var (
	dateCommentRe = regexp.MustCompile(`\([^)]*\)`)
	dateSpaceRe   = regexp.MustCompile(`\s+`)
)

// parseMailDate parses a Date header tolerantly; zero time on failure
// (caller falls back to IMAP INTERNALDATE, never to sync time).
func parseMailDate(s string) time.Time {
	s = strings.TrimSpace(dateSpaceRe.ReplaceAllString(dateCommentRe.ReplaceAllString(s, " "), " "))
	// "Tue,15 Dec ..." (missing space) breaks strict parsers.
	s = strings.Replace(s, ",", ", ", 1)
	s = dateSpaceRe.ReplaceAllString(s, " ")
	if s == "" {
		return time.Time{}
	}
	if t, err := mail.ParseDate(s); err == nil {
		return t
	}
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	// Drop weekday prefix and retry.
	if i := strings.Index(s, ", "); i >= 0 {
		rest := s[i+2:]
		for _, layout := range dateLayouts {
			if t, err := time.Parse(layout, rest); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

var addrRe = regexp.MustCompile(`<([^<>\s]+@[^<>\s]+)>`)

// parseFrom splits a decoded From header into display name and address.
func parseFrom(raw string) (name, addr string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	if a, err := mail.ParseAddress(raw); err == nil {
		name = strings.Trim(strings.TrimSpace(a.Name), `"`)
		if name == "" {
			name = a.Address
		}
		return name, a.Address
	}
	if m := addrRe.FindStringSubmatch(raw); m != nil {
		addr = m[1]
		name = strings.Trim(strings.TrimSpace(strings.Replace(raw, m[0], "", 1)), `"' `)
		if name == "" {
			name = addr
		}
		return name, addr
	}
	return strings.Trim(raw, `"' `), ""
}

// ParseMessage turns raw RFC822 bytes into a Message (without IDs).
func ParseMessage(raw []byte) (*Message, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	fromName, fromAddr := parseFrom(decodeHeader(msg.Header.Get("From")))
	m := &Message{
		MessageID: strings.TrimSpace(msg.Header.Get("Message-Id")),
		Subject:   decodeHeader(msg.Header.Get("Subject")),
		FromName:  fromName,
		FromEmail: fromAddr,
		To:        decodeHeader(msg.Header.Get("To")),
		Size:      len(raw),
	}
	if fromAddr != "" && fromName != fromAddr {
		m.From = fromName + " <" + fromAddr + ">"
	} else {
		m.From = fromName
	}
	m.Date = parseMailDate(msg.Header.Get("Date"))
	var textParts, htmlParts []string
	var walk func(h mail.Header, body io.Reader) error
	walk = func(h mail.Header, body io.Reader) error {
		ct := h.Get("Content-Type")
		mediaType, params, _ := mime.ParseMediaType(ct)
		if mediaType == "" {
			mediaType = "text/plain"
		}
		if strings.HasPrefix(mediaType, "multipart/") {
			mr := multipart.NewReader(body, params["boundary"])
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					return nil // tolerate broken parts
				}
				walk(mail.Header(part.Header), part)
			}
			return nil
		}
		data, err := io.ReadAll(decodeTransfer(h, body))
		if err != nil {
			return nil
		}
		disp := h.Get("Content-Disposition")
		if strings.HasPrefix(disp, "attachment") || params["name"] != "" && mediaType != "text/plain" && mediaType != "text/html" {
			m.HasAttach = true
			return nil
		}
		text := decodeCharset(data, params["charset"])
		switch mediaType {
		case "text/plain":
			textParts = append(textParts, text)
		case "text/html":
			htmlParts = append(htmlParts, text)
		default:
			m.HasAttach = true
		}
		return nil
	}
	walk(msg.Header, msg.Body)
	m.BodyText = strings.TrimSpace(strings.Join(textParts, "\n"))
	m.BodyHTML = strings.Join(htmlParts, "\n")
	if m.BodyText == "" && m.BodyHTML != "" {
		m.BodyText = stripHTML(m.BodyHTML)
	}
	m.Snippet = MakeSnippet(m.BodyText, m.BodyHTML)
	return m, nil
}

func decodeTransfer(h mail.Header, body io.Reader) io.Reader {
	switch strings.ToLower(h.Get("Content-Transfer-Encoding")) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		return quotedprintable.NewReader(body)
	default:
		return body
	}
}

func decodeCharset(data []byte, charset string) string {
	if charset == "" || strings.EqualFold(charset, "utf-8") || strings.EqualFold(charset, "us-ascii") {
		if utf8.Valid(data) {
			return string(data)
		}
		// fall through: many CN mails lie about charset
		charset = "gb18030"
	}
	r := charsetReader(charset, bytes.NewReader(data))
	out, err := io.ReadAll(r)
	if err != nil {
		return string(data)
	}
	return string(out)
}

var (
	scriptStyleRe = regexp.MustCompile(`(?is)<(script|style|head|noscript|title)[^>]*>.*?</(script|style|head|noscript|title)>`)
	commentRe     = regexp.MustCompile(`(?s)<!--.*?-->`)
	tagRe         = regexp.MustCompile(`(?s)<[^>]+>`)
)

// stripHTML extracts visible text: script/style/head content and comments
// are removed entirely so CSS/JS never leaks into snippets or plain text.
func stripHTML(s string) string {
	s = commentRe.ReplaceAllString(s, " ")
	s = scriptStyleRe.ReplaceAllString(s, " ")
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.Join(strings.Fields(s), " ")
}

// MakeSnippet builds a clean one-line preview, preferring HTML-derived
// text when the plain part looks like markup/code leftovers.
func MakeSnippet(bodyText, bodyHTML string) string {
	text := strings.Join(strings.Fields(bodyText), " ")
	if bodyHTML != "" {
		if fromHTML := stripHTML(bodyHTML); fromHTML != "" &&
			(text == "" || looksLikeCode(text)) {
			text = fromHTML
		}
	}
	return snippet(text, 140)
}

func looksLikeCode(s string) bool {
	head := s
	if len(head) > 200 {
		head = head[:200]
	}
	for _, marker := range []string{"{", "function ", "var ", ".clearfix", "@media", "display:", "<style", "<script"} {
		if strings.Contains(head, marker) {
			return true
		}
	}
	return false
}

func snippet(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
