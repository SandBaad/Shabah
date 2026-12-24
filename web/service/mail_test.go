package service

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database/model"
)

// fakeMail is a small mail server; it hands over what it received.
func fakeMail(t *testing.T, security, auth string) (int, chan string) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	mailRoots = x509.NewCertPool()
	mailRoots.AddCert(leaf)
	conf := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	l, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close(); mailRoots = nil })
	got := make(chan string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { c.Close() }()
		secure := security == "tls"
		if secure {
			c = tls.Server(c, conf)
		}
		r, log := bufio.NewReader(c), ""
		say := func(s string) { fmt.Fprint(c, s+"\r\n") }
		say("220 hi")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				got <- log + "\nCLOSED"
				return
			}
			line = strings.TrimSpace(line)
			log += line + "\n"
			switch cmd := strings.ToUpper(line); {
			case strings.HasPrefix(cmd, "EHLO"):
				if security == "starttls" && !secure {
					say("250-hi\r\n250 STARTTLS")
				} else {
					say("250-hi\r\n250 AUTH " + auth)
				}
			case cmd == "STARTTLS":
				say("220 go")
				c = tls.Server(c, conf)
				r, secure = bufio.NewReader(c), true
			case strings.HasPrefix(cmd, "AUTH PLAIN"):
				if raw, _ := base64.StdEncoding.DecodeString(line[11:]); string(raw) == "\x00me@example.com\x00secret" {
					say("235 ok")
				} else {
					say("535 wrong password")
				}
			case cmd == "AUTH LOGIN":
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				u, _ := r.ReadString('\n')
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				p, _ := r.ReadString('\n')
				du, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(u))
				dp, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(p))
				if string(du) == "me@example.com" && string(dp) == "secret" {
					say("235 ok")
				} else {
					say("535 no")
				}
			case cmd == "DATA":
				say("354 go")
				data := ""
				for {
					l, err := r.ReadString('\n')
					if err != nil || l == ".\r\n" {
						break
					}
					data += l
				}
				got <- data
				say("250 ok")
			case cmd == "QUIT":
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, got
}

func TestMail(t *testing.T) {
	for _, k := range [][2]string{{"starttls", "PLAIN LOGIN"}, {"tls", "PLAIN"}, {"starttls", "LOGIN"}} {
		port, got := fakeMail(t, k[0], k[1])
		m := MailConfig{Host: "localhost", Port: port, User: "me@example.com", Pass: "secret", Name: "پنل\r\nBcc: x@y.z", To: "a@example.com; b@example.com,", Security: k[0]}
		if err := m.Send("ایکس‌ری متوقف شد\r\nX: 1", "خط یک <b>\nخط دو"); err != nil {
			t.Fatal(k, err)
		}
		msg, err := mail.ReadMessage(strings.NewReader(<-got))
		if err != nil {
			t.Fatal(err)
		}
		if msg.Header.Get("Bcc") != "" || msg.Header.Get("X") != "" {
			t.Fatal("a line break in a name made a new header")
		}
		subject, _ := (&mime.WordDecoder{}).DecodeHeader(msg.Header.Get("Subject"))
		to, _ := msg.Header.AddressList("To")
		body, _ := io.ReadAll(base64.NewDecoder(base64.StdEncoding, msg.Body))
		if subject != "ایکس‌ری متوقف شد X: 1" || len(to) != 2 || !strings.Contains(string(body), "خط یک &lt;b&gt;<br>خط دو") || !strings.Contains(string(body), `dir="rtl"`) {
			t.Fatal(subject, to, string(body))
		}
	}
	port, _ := fakeMail(t, "starttls", "PLAIN")
	if err := (MailConfig{Host: "localhost", Port: port, User: "me@example.com", Pass: "bad", To: "a@example.com", Security: "starttls"}).Send("s", "t"); err == nil || strings.Contains(err.Error(), "bad") {
		t.Fatal("a wrong password must be reported, without showing it:", err)
	}
	port, _ = fakeMail(t, "none", "PLAIN")
	if err := (MailConfig{Host: "localhost", Port: port, User: "me@example.com", To: "a@example.com", Security: "starttls"}).Send("s", "t"); err == nil {
		t.Fatal("must not go on without encryption when it was asked for")
	}
	if err := (MailConfig{Host: "x", User: "me@example.com"}).Send("s", "t"); !errors.Is(err, ErrMailSetup) {
		t.Fatal(err)
	}
	port, _ = fakeMail(t, "tls", "PLAIN")
	mailRoots = x509.NewCertPool()
	if err := (MailConfig{Host: "localhost", Port: port, User: "me@example.com", To: "a@example.com", Security: "tls"}).Send("s", "t"); err == nil {
		t.Fatal("an unknown certificate must be refused")
	}
}

func TestClientStates(t *testing.T) {
	now := time.Now()
	in := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	l := []PersonView{
		{Active: true, Person: model.Person{Id: 1, Shared: true, Enable: true, ExpiryTime: in(-time.Hour)}},
		{Active: true, Person: model.Person{Id: 2, Shared: true, Enable: true, ExpiryTime: in(24 * time.Hour)}},
		{Active: true, Person: model.Person{Id: 3, Shared: true, Enable: true, ExpiryTime: in(240 * time.Hour)}},
		{Active: true, Person: model.Person{Id: 4, Shared: true, Enable: true, Total: 10 << 30}, Up: 5 << 30, Down: 5 << 30},
		{Active: true, Person: model.Person{Id: 5, Shared: true, Enable: true, Total: 10 << 30}, Down: 95 << 30 / 10},
		{Person: model.Person{Id: 6, ExpiryTime: in(-time.Hour)}},
		{Active: true, Person: model.Person{Id: 7, Shared: true, Enable: true}},
		{Active: true, Person: model.Person{Id: 8, Shared: true, Enable: true, ExpiryTime: -86400000}}, // starts with the first use
		{Person: model.Person{Id: 9, Enable: true}},                                                    // every config is out
	}
	over, soon := clientStates(l, now, 3, 1)
	if len(over) != 3 || !over[1] || !over[4] || !over[9] || len(soon) != 2 || !soon[2] || !soon[5] {
		t.Fatal(over, soon)
	}
	if _, soon = clientStates(l, now, 0, 0); len(soon) != 0 {
		t.Fatal(soon)
	}
}
