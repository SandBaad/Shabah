package network

import (
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"time"
)

// Inside is where a server answers whose certificate cannot be used: HTTPS was
// asked for, so nothing leaves this machine without it. An SSH tunnel, or a
// proxy here with a certificate of its own, still gets through.
const Inside = "127.0.0.1"

// ChosenTLS is nil when no certificate was chosen, which is plain HTTP on
// purpose, and an error when the chosen one cannot be used.
func ChosenTLS(certFile, keyFile, domain string) (*tls.Config, error) {
	if certFile == "" && keyFile == "" {
		return nil, nil
	}
	f := &certFiles{cert: certFile, key: keyFile}
	first, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	f.now, f.seen, f.at = &first, f.stamp(), time.Now()
	c := NewTLSConfig(first, domain)
	allows := c.GetCertificate
	c.Certificates = nil
	c.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if allows != nil {
			if _, err := allows(hello); err != nil {
				return nil, err
			}
		}
		return f.get(), nil
	}
	return c, nil
}

// certFiles is a certificate that somebody else renews on the disk, such as
// acme.sh. The new one is used within a minute, without a restart.
type certFiles struct {
	cert, key string

	mu   sync.Mutex
	now  *tls.Certificate
	seen string
	at   time.Time
}

func (f *certFiles) stamp() string {
	out := ""
	for _, p := range []string{f.cert, f.key} {
		if st, err := os.Stat(p); err == nil {
			out += fmt.Sprint(st.ModTime().UnixNano(), " ", st.Size(), " ")
		}
	}
	return out
}

var certLookEvery = time.Minute

func (f *certFiles) get() *tls.Certificate {
	f.mu.Lock()
	defer f.mu.Unlock()
	if time.Since(f.at) < certLookEvery {
		return f.now
	}
	f.at = time.Now()
	if s := f.stamp(); s != f.seen {
		// one of the two may be written already and the other not yet
		if c, err := tls.LoadX509KeyPair(f.cert, f.key); err == nil {
			f.now, f.seen = &c, s
		}
	}
	return f.now
}

// Listen opens the port, for HTTPS when there is a configuration for it.
func Listen(host string, port int, c *tls.Config) (net.Listener, error) {
	l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil || c == nil {
		return l, err
	}
	return tls.NewListener(NewAutoHttpsListener(l), c), nil
}
