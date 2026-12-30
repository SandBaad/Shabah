package service

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/logger"

	"golang.org/x/crypto/acme"
)

// ---------------------------------------------------------------------------
// The certificate of the subscription came along when this server became the
// main one, but whatever renewed it stayed on the other. So this server renews
// it itself, in the files it came in.
// ---------------------------------------------------------------------------

const certSoon = 25 * 24 * time.Hour

var (
	acmeURL    = acme.LetsEncryptURL
	acmeClient *http.Client // of a test
	acmePort   = 80
	acmeOpen   atomic.Bool // the port is needed right now
	certTurn   sync.Mutex
)

// RenewSubCert is called every few hours.
func RenewSubCert() {
	if !certTurn.TryLock() {
		return
	}
	defer certTurn.Unlock()
	if LoadNodeIdentity() != nil || loadServe().Step != "" {
		return
	}
	set := &SettingService{}
	cert, _ := set.GetSubCertFile()
	key, _ := set.GetSubKeyFile()
	if filepath.Dir(cert) != mirrorFiles() || filepath.Dir(key) != mirrorFiles() {
		return // it has somebody who looks after it
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || time.Until(leaf.NotAfter) > min(certSoon, leaf.NotAfter.Sub(leaf.NotBefore)/3) {
		return
	}
	names := leaf.DNSNames
	if len(names) == 0 || slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "*") }) {
		logger.Warning("the certificate of the subscription ends on ", leaf.NotAfter.Format("2006-01-02"), " and cannot be renewed here: put one for this server in the settings")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := orderCert(ctx, names, cert, key); err != nil {
		logger.Warning("the certificate of the subscription ends on ", leaf.NotAfter.Format("2006-01-02"), " and was not renewed, next try in some hours: ", err)
		return
	}
	logger.Info("the certificate of the subscription was renewed")
}

func acmeAccount() (*ecdsa.PrivateKey, error) {
	path := filepath.Join(config.GetDBFolderPath(), "acme-account.pem")
	if b, err := os.ReadFile(path); err == nil {
		if p, _ := pem.Decode(b); p != nil {
			return x509.ParseECPrivateKey(p.Bytes)
		}
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	b, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return k, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b}), 0o600)
}

func orderCert(ctx context.Context, names []string, certFile, keyFile string) error {
	account, err := acmeAccount()
	if err != nil {
		return err
	}
	c := &acme.Client{Key: account, DirectoryURL: acmeURL, HTTPClient: acmeClient}
	if _, err := c.Register(ctx, &acme.Account{}, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return err
	}
	order, err := c.AuthorizeOrder(ctx, acme.DomainIDs(names...))
	if err != nil {
		return err
	}
	var mu sync.Mutex
	answers := map[string]string{}
	acmeOpen.Store(true)
	(&FirewallService{}).Sync()
	defer func() {
		acmeOpen.Store(false)
		(&FirewallService{}).SyncAsync()
	}()
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", acmePort))
	if err != nil {
		return err
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		a, ok := answers[r.URL.Path]
		mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(a))
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	for _, u := range order.AuthzURLs {
		a, err := c.GetAuthorization(ctx, u)
		if err != nil {
			return err
		}
		if a.Status == acme.StatusValid {
			continue
		}
		i := slices.IndexFunc(a.Challenges, func(x *acme.Challenge) bool { return x.Type == "http-01" })
		if i < 0 {
			return errors.New("the authority offers no check over HTTP")
		}
		ch := a.Challenges[i]
		text, err := c.HTTP01ChallengeResponse(ch.Token)
		if err != nil {
			return err
		}
		mu.Lock()
		answers[c.HTTP01ChallengePath(ch.Token)] = text
		mu.Unlock()
		if _, err := c.Accept(ctx, ch); err != nil {
			return err
		}
		if _, err := c.WaitAuthorization(ctx, u); err != nil {
			return err
		}
	}
	uri := order.URI
	if order, err = c.WaitOrder(ctx, uri); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: names}, key)
	if err != nil {
		return err
	}
	der, _, err := c.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil { // not every authority says in its answer where to ask on
		done, again := c.WaitOrder(ctx, uri)
		if again != nil || done.CertURL == "" {
			return err
		}
		if der, err = c.FetchCert(ctx, done.CertURL, true); err != nil {
			return err
		}
	}
	var chain []byte
	for _, d := range der {
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: d})...)
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})
	if _, err := tls.X509KeyPair(chain, keyPEM); err != nil {
		return err
	}
	for path, b := range map[string][]byte{keyFile: keyPEM, certFile: chain} {
		tmp := path + ".new"
		if err := os.WriteFile(tmp, b, 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
	}
	return nil
}
