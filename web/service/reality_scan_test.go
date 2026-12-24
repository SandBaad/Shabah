package service

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
)

// fakeInternet serves one TLS site under many names and addresses.
func fakeInternet(t *testing.T, cfg func(*tls.Config), h http.HandlerFunc) (dns map[string]string, ptr map[string]string) {
	t.Helper()
	if err := database.InitDB(filepath.Join(t.TempDir(), "x-ui.db")); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{}
	if cfg != nil {
		cfg(srv.TLS)
	}
	srv.StartTLS()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate()) // valid for example.com and *.example.com
	dns, ptr = map[string]string{}, map[string]string{}
	r, l, p, d, x, g := scanRoots, scanLookupIP, scanLookupPTR, scanDial, lookupTXT, scanGap
	t.Cleanup(func() {
		StopRealityScan()
		srv.Close()
		scanRoots, scanLookupIP, scanLookupPTR, scanDial, lookupTXT, scanGap = r, l, p, d, x, g
	})
	scanRoots, scanGap = pool, time.Microsecond
	scanLookupIP = func(_ context.Context, h string) ([]net.IP, error) {
		if a := dns[h]; a != "" {
			return []net.IP{net.ParseIP(a)}, nil
		}
		return nil, errors.New("no such host")
	}
	scanLookupPTR = func(_ context.Context, ip string) ([]string, error) {
		if n := ptr[ip]; n != "" {
			return []string{n + "."}, nil
		}
		return nil, errors.New("none")
	}
	scanDial = func(ctx context.Context, _, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		for _, a := range dns {
			if a == host {
				return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
			}
		}
		return nil, errors.New("refused")
	}
	lookupTXT = func(_ context.Context, name string) ([]string, error) {
		if name == "AS64500.asn.cymru.com" {
			return []string{"64500 | DE | ripencc | 2010 | EXAMPLE-NET Example Hosting, DE"}, nil
		}
		return []string{"64500 | 198.51.0.0/16 | DE | ripencc | 2010"}, nil
	}
	return dns, ptr
}

func runScan(t *testing.T, mode, target string) RealityScanState {
	t.Helper()
	if err := StartRealityScan(mode, target, "65.21.5.10"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ {
		if st := RealityScanStatus(); st.Phase == "done" {
			return st
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("scan did not end")
	return RealityScanState{}
}

func TestRealityTargetMeasured(t *testing.T) {
	page := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<a href="/about-us">a</a><img src="/img/logo.svg"><a href="//cdn.example/x">c</a><a href="https://other.example/">x</a>`))
	}
	dns, _ := fakeInternet(t, nil, page)
	dns["www.example.com"], dns["example.com"] = "65.21.5.77", "65.21.5.77"
	st := runScan(t, "one", "www.example.com")
	if len(st.Results) != 1 {
		t.Fatalf("%+v", st)
	}
	r := st.Results[0]
	if !r.OK || !r.TLS13 || !r.H2 || !r.X25519 || r.Near != "block" || r.Net != "EXAMPLE-NET Example Hosting" {
		t.Fatalf("%+v", r)
	}
	if len(r.Names) != 2 || len(r.Paths) != 2 || r.Paths[0] != "/about-us" {
		t.Fatalf("names %v paths %v", r.Names, r.Paths)
	}
	dns["www.example.com"] = "65.21.5.10"
	if r := runScan(t, "one", "www.example.com:443").Results[0]; r.OK || r.Reason != "itself" {
		t.Fatalf("the server itself is no target: %+v", r)
	}
	for _, bad := range []string{"localhost", "127.0.0.1", "a b.com", "x.com:99999", "http://x.com"} {
		if StartRealityScan("one", bad, "65.21.5.10") == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRealityTargetRefused(t *testing.T) {
	dns, _ := fakeInternet(t, func(c *tls.Config) { c.MaxVersion = tls.VersionTLS12 }, func(http.ResponseWriter, *http.Request) {})
	dns["www.example.com"], dns["wrong.test"] = "65.21.5.77", "65.21.5.78"
	if r := runScan(t, "one", "www.example.com").Results[0]; r.OK || r.Reason != "noTLS13" {
		t.Fatalf("%+v", r)
	}
	if r := runScan(t, "one", "wrong.test").Results[0]; r.OK || r.Reason != "badCert" {
		t.Fatalf("%+v", r)
	}
	dns2, _ := fakeInternet(t, nil, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Cf-Ray", "1") })
	dns2["www.example.com"] = "65.21.5.77"
	if r := runScan(t, "one", "www.example.com").Results[0]; r.OK || r.Reason != "cloudflare" {
		t.Fatalf("%+v", r)
	}
}

func TestRealityNeighbours(t *testing.T) {
	dns, ptr := fakeInternet(t, nil, func(http.ResponseWriter, *http.Request) {})
	dns["www.example.com"], dns["example.com"], dns["mail.example.com"] = "65.21.5.77", "65.21.5.77", "65.21.5.77"
	ptr["65.21.5.77"] = "mail.example.com"
	ptr["65.21.5.78"] = "static.78.5.21.65.clients.your-server.de"
	ptr["65.21.5.10"] = "mine.example.com"
	st := runScan(t, "near", "")
	if len(st.Results) != 3 || st.Done != st.Total {
		t.Fatalf("%d results, %d of %d: %+v", len(st.Results), st.Done, st.Total, st.Results)
	}
	for _, r := range st.Results {
		if r.Near == "" || !r.OK {
			t.Fatalf("%+v", r)
		}
	}
	// without reverse names only the certificates tell
	delete(ptr, "65.21.5.77")
	if st = runScan(t, "near", ""); len(st.Results) != 0 {
		t.Fatalf("%+v", st.Results)
	}
	if st = runScan(t, "deep", ""); len(st.Results) == 0 {
		t.Fatal("the direct scan found nothing")
	}
}
