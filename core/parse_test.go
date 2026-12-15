package core

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"bytes"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
	"io"
)

func gbkBytes(s string) []byte {
	out, _ := io.ReadAll(transform.NewReader(strings.NewReader(s),
		simplifiedchinese.GBK.NewEncoder()))
	return out
}

func TestParseDateAndFrom(t *testing.T) {
	raw := "From: \"QQ安全中心\" <service@tencent.com>\r\n" +
		"Subject: hello\r\n" +
		"Date: Tue,15 Dec 2026 09:33:12 +0800\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\nbody\r\n"
	m, err := ParseMessage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if m.Date.Year() != 2026 || m.Date.Hour() != 9 {
		t.Errorf("date not parsed: %v", m.Date)
	}
	if m.FromName != "QQ安全中心" || m.FromEmail != "service@tencent.com" {
		t.Errorf("from split: %q %q", m.FromName, m.FromEmail)
	}
}

func TestParseDateFallbackZero(t *testing.T) {
	if got := parseMailDate("not a date"); !got.IsZero() {
		t.Errorf("bad date should be zero, got %v", got)
	}
	if got := parseMailDate("2026-12-15 09:33:12"); got.Hour() != 9 {
		t.Errorf("iso-ish date: %v", got)
	}
	internal := ParseInternalDate("15-Dec-2026 09:33:00 +0800")
	if internal.IsZero() || internal.Day() != 15 {
		t.Errorf("internaldate: %v", internal)
	}
	_ = time.Now
}

func TestGBKSubjectEncodedWord(t *testing.T) {
	enc := base64.StdEncoding.EncodeToString(gbkBytes("QQ空间好友动态提醒"))
	raw := "From: qzone@tencent.com\r\nSubject: =?GBK?B?" + enc + "?=\r\n\r\nx\r\n"
	m, err := ParseMessage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if m.Subject != "QQ空间好友动态提醒" {
		t.Errorf("gbk subject: %q", m.Subject)
	}
}

func TestRawGBKSubject(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString("From: qzone@tencent.com\r\nSubject: ")
	buf.Write(gbkBytes("好友生日提醒服务"))
	buf.WriteString("\r\n\r\nx\r\n")
	m, err := ParseMessage(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if m.Subject != "好友生日提醒服务" {
		t.Errorf("raw gbk subject: %q", m.Subject)
	}
}

func TestSnippetStripsStyleScript(t *testing.T) {
	htmlBody := `<html><head><style>.clearfix:after{content:".";display:block}</style></head>` +
		`<body><script>var bosImg=new Image();bosImg.src='http://btrace.qq.com/collect';</script>` +
		`<p>微博头条和微博频道</p><p>正文内容在这里</p></body></html>`
	raw := "From: hotweibo@qq.com\r\nSubject: 热门微博\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n\r\n" + htmlBody + "\r\n"
	m, err := ParseMessage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"clearfix", "bosImg", "btrace", "display"} {
		if strings.Contains(m.Snippet, bad) || strings.Contains(m.BodyText, bad) {
			t.Errorf("snippet/body leaks %q: snippet=%q body=%q", bad, m.Snippet, m.BodyText)
		}
	}
	if !strings.Contains(m.Snippet, "微博头条") {
		t.Errorf("snippet missing text: %q", m.Snippet)
	}
}
