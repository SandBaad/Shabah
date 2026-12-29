package network

import (
	"crypto/tls"
	"net"
	"strconv"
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
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	return NewTLSConfig(cert, domain), nil
}

// Listen opens the port, for HTTPS when there is a configuration for it.
func Listen(host string, port int, c *tls.Config) (net.Listener, error) {
	l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil || c == nil {
		return l, err
	}
	return tls.NewListener(NewAutoHttpsListener(l), c), nil
}
