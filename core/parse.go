package core

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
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
	switch strings.ToLower(charset) {
	case "gbk", "gb2312", "gb18030", "x-gbk":
		return transform.NewReader(input, simplifiedchinese.GB18030.NewDecoder())
	default:
		return input
	}
}

func decodeHeader(s string) string {
	if s == "" {
		return ""
	}
	out, err := headerDecoder.DecodeHeader(s)
	if err != nil {
		return s
	}
	return strings.TrimSpace(out)
}

// ParseMessage turns raw RFC822 bytes into a Message (without IDs).
func ParseMessage(raw []byte) (*Message, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	m := &Message{
		MessageID: strings.TrimSpace(msg.Header.Get("Message-Id")),
		Subject:   decodeHeader(msg.Header.Get("Subject")),
		From:      decodeHeader(msg.Header.Get("From")),
		To:        decodeHeader(msg.Header.Get("To")),
		Size:      len(raw),
	}
	if t, err := msg.Header.Date(); err == nil {
		m.Date = t
	} else {
		m.Date = time.Now()
	}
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
	m.Snippet = snippet(m.BodyText, 140)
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

func stripHTML(s string) string {
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
			b.WriteByte(' ')
		case !inTag:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func snippet(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

var _ = fmt.Sprintf
