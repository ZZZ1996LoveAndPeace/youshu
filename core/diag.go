package core

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// DiagStep is one stage of a connection diagnosis.
type DiagStep struct {
	Name   string `json:"name"` // dns | tls | auth
	Label  string `json:"label"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Millis int64  `json:"millis"`
}

// DiagnoseAccount dispatches to the IMAP or POP3 diagnosis.
func DiagnoseAccount(protocol, email, host string, port int, security, authCode string) []DiagStep {
	if protocol == ProtocolPOP3 {
		return DiagnosePOP3(email, host, port, security, authCode)
	}
	return Diagnose(email, host, port, authCode)
}

// DiagnosePOP3 runs the POP3 equivalent: DNS, TCP+TLS with greeting
// wait, then USER/PASS. Stores nothing.
func DiagnosePOP3(email, host string, port int, security, authCode string) []DiagStep {
	if port == 0 {
		port = 995
	}
	if security == "" {
		security = "ssl"
	}
	var steps []DiagStep
	start := time.Now()
	addrs, err := net.DefaultResolver.LookupHost(context.Background(), host)
	step := DiagStep{Name: "dns", Label: "域名解析", Millis: time.Since(start).Milliseconds()}
	if err != nil || len(addrs) == 0 {
		step.Detail = fmt.Sprintf("解析 %s 失败：%v", host, err)
		return append(steps, step)
	}
	step.OK = true
	step.Detail = fmt.Sprintf("%s → %s", host, strings.Join(addrs, ", "))
	steps = append(steps, step)

	start = time.Now()
	c, err := DialPOP3(host, port, security)
	step = DiagStep{Name: "tls", Label: "POP3 连接与 TLS 握手", Millis: time.Since(start).Milliseconds()}
	if err != nil {
		step.Detail = fmt.Sprintf("连接 %s:%d 失败：%v", host, port, err)
		return append(steps, step)
	}
	defer c.Quit()
	step.OK = true
	step.Detail = fmt.Sprintf("%s:%d，greeting 正常", host, port)
	steps = append(steps, step)

	step = DiagStep{Name: "auth", Label: "账号认证"}
	if authCode == "" {
		step.Detail = "未提供授权码，跳过认证（编辑账号时留空表示沿用已保存授权码）"
		return append(steps, step)
	}
	start = time.Now()
	err = c.Login(email, authCode)
	step.Millis = time.Since(start).Milliseconds()
	if err != nil {
		step.Detail = "认证失败：" + err.Error() + "。请确认已在邮箱网页端开启 POP3 服务，并使用授权码/应用专用密码（不是登录密码）。"
		return append(steps, step)
	}
	step.OK = true
	step.Detail = email + " 登录成功（POP3 只读收信，不删服务器原件）"
	return append(steps, step)
}

// Diagnose runs a step-by-step IMAP connection check: DNS resolution,
// TCP+TLS handshake with greeting wait (QQ quirk included), then LOGIN
// (+ RFC 2971 ID for NetEase). It stores nothing. authCode may be empty,
// in which case the auth step is skipped.
func Diagnose(email, host string, port int, authCode string) []DiagStep {
	if port == 0 {
		port = 993
	}
	var steps []DiagStep

	// 1. DNS
	start := time.Now()
	addrs, err := net.DefaultResolver.LookupHost(context.Background(), host)
	step := DiagStep{Name: "dns", Label: "域名解析", Millis: time.Since(start).Milliseconds()}
	if err != nil || len(addrs) == 0 {
		step.Detail = fmt.Sprintf("解析 %s 失败：%v", host, err)
		return append(steps, step)
	}
	step.OK = true
	step.Detail = fmt.Sprintf("%s → %s", host, strings.Join(addrs, ", "))
	steps = append(steps, step)

	// 2. TCP + TLS + greeting
	start = time.Now()
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	d := &net.Dialer{Timeout: 15 * time.Second}
	conn, err := tls.DialWithDialer(d, "tcp", addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	step = DiagStep{Name: "tls", Label: "IMAP 连接与 TLS 握手", Millis: time.Since(start).Milliseconds()}
	if err != nil {
		step.Detail = fmt.Sprintf("连接 %s 失败：%v", addr, err)
		return append(steps, step)
	}
	c := &IMAPClient{conn: conn, r: bufio.NewReader(conn)}
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	greeting, err := c.readLine()
	step.Millis = time.Since(start).Milliseconds()
	if err != nil {
		conn.Close()
		step.Detail = "等待服务器 greeting 失败：" + err.Error()
		return append(steps, step)
	}
	if !strings.HasPrefix(greeting, "* OK") && !strings.HasPrefix(greeting, "* PREAUTH") {
		conn.Close()
		step.Detail = "服务器 greeting 异常：" + strings.TrimSpace(greeting)
		return append(steps, step)
	}
	step.OK = true
	step.Detail = fmt.Sprintf("%s，greeting：%s", addr, strings.TrimSpace(greeting))
	steps = append(steps, step)
	defer c.Close()

	// 3. Auth
	step = DiagStep{Name: "auth", Label: "账号认证"}
	if authCode == "" {
		step.Detail = "未提供授权码，跳过认证（编辑账号时留空表示沿用已保存授权码）"
		return append(steps, step)
	}
	start = time.Now()
	err = c.Login(email, authCode)
	step.Millis = time.Since(start).Milliseconds()
	if err != nil {
		step.Detail = "认证失败：" + err.Error() + "。请确认已在邮箱网页端开启 IMAP 服务，并使用授权码/应用专用密码（不是登录密码）。"
		return append(steps, step)
	}
	step.OK = true
	step.Detail = email + " 登录成功"
	return append(steps, step)
}
