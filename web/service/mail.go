package service

import (
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// MailConfig is how the panel reaches a mail server.
type MailConfig struct {
	Host, User, Pass, From, Name, To string
	Port                             int
	Security                         string // starttls, tls or none
}

var (
	ErrMailSetup = errors.New("the server, the sender or the recipient is missing")
	mailRoots    *x509.CertPool // only set in tests
)

func (s *SettingService) MailConfig() MailConfig {
	get := func(k string) string { v, _ := s.getString(k); return strings.TrimSpace(v) }
	port, _ := strconv.Atoi(get("smtpPort"))
	return MailConfig{Host: get("smtpHost"), Port: port, User: get("smtpUser"), Pass: get("smtpPass"), From: get("smtpFrom"), Name: get("smtpName"), To: get("smtpTo"), Security: get("smtpSecurity")}
}

func oneLine(v string) string { return strings.Join(strings.Fields(v), " ") }

// Send delivers one message to every recipient.
func (m MailConfig) Send(subject, text string) error {
	from := m.From
	if from == "" {
		from = m.User
	}
	sender, err := mail.ParseAddress(from)
	if err != nil || m.Host == "" {
		return ErrMailSetup
	}
	to, err := mail.ParseAddressList(strings.Trim(strings.NewReplacer(";", ",", "\n", ",").Replace(m.To), ", "))
	if err != nil || len(to) == 0 {
		return ErrMailSetup
	}
	if m.Name != "" {
		sender.Name = oneLine(m.Name)
	}
	if m.Port <= 0 {
		m.Port = 587
	}
	addr, dialer, conf := net.JoinHostPort(m.Host, strconv.Itoa(m.Port)), &net.Dialer{Timeout: 10 * time.Second}, &tls.Config{ServerName: m.Host, RootCAs: mailRoots}
	var conn net.Conn
	if m.Security == "tls" {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, conf)
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("no connection: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	c, err := smtp.NewClient(conn, m.Host)
	if err != nil {
		return fmt.Errorf("the server did not greet: %w", err)
	}
	defer c.Close()
	if m.Security == "" || m.Security == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the server offers no STARTTLS on this port")
		}
		if err := c.StartTLS(conf); err != nil {
			return fmt.Errorf("encryption failed: %w", err)
		}
	}
	if m.User != "" && m.Pass != "" && m.Security != "none" { // never a password in the open
		var auth smtp.Auth = smtp.PlainAuth("", m.User, m.Pass, m.Host)
		if _, ways := c.Extension("AUTH"); !strings.Contains(ways, "PLAIN") && strings.Contains(ways, "LOGIN") {
			auth = &loginAuth{m.User, m.Pass}
		}
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("login refused: %w", err)
		}
	}
	if err := c.Mail(sender.Address); err != nil {
		return fmt.Errorf("the sender was refused: %w", err)
	}
	names := make([]string, 0, len(to))
	for _, t := range to {
		if err := c.Rcpt(t.Address); err != nil {
			return fmt.Errorf("%s was refused: %w", t.Address, err)
		}
		names = append(names, t.String())
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("the message was refused: %w", err)
	}
	if _, err := io.WriteString(w, mailBody(sender.String(), strings.Join(names, ", "), subject, text)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("the message was refused: %w", err)
	}
	_ = c.Quit()
	return nil
}

func mailBody(from, to, subject, text string) string {
	id := make([]byte, 12)
	_, _ = rand.Read(id)
	dir := "ltr"
	for _, r := range text {
		if r >= 0x600 && r <= 0x6ff {
			dir = "rtl"
			break
		}
	}
	body := `<div dir="` + dir + `" style="font:15px/1.8 Tahoma,Arial,sans-serif;color:#0b1220">` + strings.ReplaceAll(html.EscapeString(text), "\n", "<br>") + "</div>"
	enc := base64.StdEncoding.EncodeToString([]byte(body))
	var lines strings.Builder
	for len(enc) > 76 {
		lines.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	lines.WriteString(enc + "\r\n")
	return "From: " + from + "\r\nTo: " + to + "\r\nSubject: " + mime.BEncoding.Encode("UTF-8", oneLine(subject)) +
		"\r\nDate: " + time.Now().Format(time.RFC1123Z) + "\r\nMessage-ID: <" + hex.EncodeToString(id) + "@panel>\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" + lines.String()
}

// loginAuth is the older way to log in, the only one some servers offer.
type loginAuth struct{ user, pass string }

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("unencrypted connection")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(ask []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if strings.Contains(strings.ToLower(string(ask)), "user") {
		return []byte(a.user), nil
	}
	return []byte(a.pass), nil
}
