package service

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

// Finding a site for REALITY to borrow its handshake from. The best one lives
// in the same network as this server: then the name and the address a censor
// sees fit together. Such neighbours are found through reverse DNS, which
// never touches them; knocking on every address of the block finds more, but
// hosting companies may take it for an attack, so it is only done on request.

// RealityTarget is one site as measured from this server.
type RealityTarget struct {
	Domain  string   `json:"domain"`
	Port    int      `json:"port"`
	IP      string   `json:"ip"`
	OK      bool     `json:"ok"`
	Reason  string   `json:"reason,omitempty"` // key of the text on the page
	TLS13   bool     `json:"tls13"`
	H2      bool     `json:"h2"`
	X25519  bool     `json:"x25519"`
	PQ      bool     `json:"pq"` // post-quantum key exchange
	CertLen int      `json:"certLen"`
	RTT     int      `json:"rtt"`
	Near    string   `json:"near"` // block: same /24, net: same announced network
	Net     string   `json:"net"`
	CDN     bool     `json:"cdn"`
	Moved   string   `json:"moved,omitempty"` // it redirects to this other site
	Names   []string `json:"names"`           // SNIs to accept
	Paths   []string `json:"paths"`           // real pages, for SpiderX
	Score   int      `json:"score"`
}

type RealityScanState struct {
	Phase   string          `json:"phase"` // idle, running, done
	Mode    string          `json:"mode"`
	Done    int             `json:"done"`
	Total   int             `json:"total"`
	Results []RealityTarget `json:"results"`
	IP      string          `json:"ip"`
	Net     string          `json:"net"`
	Error   string          `json:"error,omitempty"`
}

type realityScanner struct {
	mu     sync.Mutex
	state  RealityScanState
	cancel context.CancelFunc
	run    int
}

var realityScan = &realityScanner{state: RealityScanState{Phase: "idle", Results: []RealityTarget{}}}

// well-known sites on their own servers, outside Cloudflare. Every one is
// measured before it is offered, so a site that changed simply drops out.
var popularTargets = strings.Fields(`www.amd.com www.nvidia.com www.intel.com www.samsung.com www.sony.com www.lg.com www.dell.com www.hp.com
www.lenovo.com www.asus.com www.logitech.com www.oracle.com www.ibm.com www.cisco.com www.sap.com www.siemens.com www.bosch.com www.philips.com
www.adobe.com www.autodesk.com www.vmware.com www.redhat.com ubuntu.com www.debian.org www.python.org www.mozilla.org addons.mozilla.org
www.ikea.com www.bmw.com www.mercedes-benz.com www.volkswagen.de www.toyota.com www.tesla.com www.lufthansa.com www.booking.com
www.yahoo.com dl.google.com www.amazon.com aws.amazon.com www.ebay.com www.nokia.com www.ericsson.com www.hetzner.com docs.hetzner.com
www.ovhcloud.com www.leaseweb.com www.ionos.com www.mit.edu www.stanford.edu www.ethz.ch www.tum.de www.helsinki.fi www.kth.se`)

var domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,62}$`)

var (
	scanRoots    *x509.CertPool // tests put their own authority here
	scanLookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
		return net.DefaultResolver.LookupIP(ctx, "ip4", host)
	}
	scanLookupPTR = net.DefaultResolver.LookupAddr
	scanDial      = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	scanGap       = 120 * time.Millisecond // between two knocks of a direct scan
)

// RealityScanStatus returns the running or the last scan.
func RealityScanStatus() RealityScanState {
	realityScan.mu.Lock()
	defer realityScan.mu.Unlock()
	st := realityScan.state
	st.Results = append([]RealityTarget{}, st.Results...)
	sort.SliceStable(st.Results, func(i, j int) bool { return st.Results[i].Score > st.Results[j].Score })
	return st
}

func StopRealityScan() {
	realityScan.mu.Lock()
	defer realityScan.mu.Unlock()
	if realityScan.cancel != nil {
		realityScan.cancel()
	}
	if realityScan.state.Phase == "running" {
		realityScan.state.Phase = "done"
	}
}

// StartRealityScan looks for targets in the background. mode is "popular",
// "near" (reverse DNS around this server), "deep" (also connects to every
// address of its /24) or "one" for a single site.
func StartRealityScan(mode, target, ip string) error {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		if e, err := (&TunnelService{}).endpointOf(0); err == nil {
			ip = e
		}
	}
	if ip == "" {
		ip = localPublicIPv4()
	}
	self := net.ParseIP(ip).To4()
	if self != nil && !isPublicIPv4(self) {
		self = nil
	}
	var sites []string
	port := 443
	switch mode {
	case "popular":
		sites = popularTargets
	case "near", "deep":
		if self == nil {
			return errors.New("this server's public IPv4 is not known; enter it")
		}
	case "one":
		host, p, err := net.SplitHostPort(strings.TrimSpace(target))
		if err != nil {
			host = strings.TrimSpace(target)
		} else if port, err = strconv.Atoi(p); err != nil || port < 1 || port > 65535 {
			return errors.New("invalid port")
		}
		host = strings.ToLower(host)
		if !domainPattern.MatchString(host) {
			return errors.New("enter a site such as www.example.com")
		}
		sites = []string{host}
	default:
		return errors.New("unknown scan")
	}
	StopRealityScan()
	s := realityScan
	s.mu.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	s.run++
	run := s.run
	s.cancel = cancel
	s.state = RealityScanState{Phase: "running", Mode: mode, Total: len(sites), Results: []RealityTarget{}, IP: self.String()}
	if self == nil {
		s.state.IP = ""
	}
	s.mu.Unlock()
	go func() {
		defer cancel()
		s.scan(ctx, run, mode, sites, port, self)
		s.set(run, func(st *RealityScanState) { st.Phase = "done" })
	}()
	return nil
}

// set changes the state, unless a newer scan has taken over.
func (s *realityScanner) set(run int, f func(*RealityScanState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == run {
		f(&s.state)
	}
}

func (s *realityScanner) scan(ctx context.Context, run int, mode string, sites []string, port int, self net.IP) {
	asn := ""
	if self != nil {
		c, cancel := context.WithTimeout(ctx, 4*time.Second)
		var name string
		asn, name, _, _ = networkOf(c, self.String())
		cancel()
		s.set(run, func(st *RealityScanState) { st.Net = name })
	}
	seen := map[string]bool{}
	var seenMu sync.Mutex
	first := func(d string) bool {
		seenMu.Lock()
		defer seenMu.Unlock()
		if seen[d] {
			return false
		}
		seen[d] = true
		return true
	}
	// measuring starts as soon as the first name is known
	jobs := make(chan string, 256)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for d := range jobs {
				if ctx.Err() == nil {
					t := measureTarget(ctx, d, port, self, asn)
					s.set(run, func(st *RealityScanState) {
						st.Done++
						// a name that is merely somewhere else is no neighbour
						if mode == "popular" || mode == "one" || t.OK && t.Near != "" {
							st.Results = append(st.Results, t)
						}
					})
				}
			}
		}()
	}
	add := func(d string) {
		if domainPattern.MatchString(d) && first(d) {
			s.set(run, func(st *RealityScanState) { st.Total++ })
			select {
			case jobs <- d:
			case <-ctx.Done():
			}
		}
	}
	if mode == "near" || mode == "deep" {
		s.neighbours(ctx, run, self, add)
		if mode == "deep" {
			s.knock(ctx, run, self, add)
		}
	} else {
		s.set(run, func(st *RealityScanState) { st.Total = 0 })
		for _, d := range sites {
			add(d)
		}
	}
	close(jobs)
	wg.Wait()
}

// neighbours reads the names of the addresses around this server from DNS:
// its own /24 first, then the seven others of its /21.
func (s *realityScanner) neighbours(ctx context.Context, run int, self net.IP, add func(string)) {
	base := self.Mask(net.CIDRMask(21, 32))
	own := int(self[2]) - int(base[2])
	blocks := []int{own}
	for i := range 8 {
		if i != own {
			blocks = append(blocks, i)
		}
	}
	s.set(run, func(st *RealityScanState) { st.Total += len(blocks) * 254 })
	slots := make(chan struct{}, 40)
	var wg sync.WaitGroup
	for _, b := range blocks {
		for h := 1; h < 255; h++ {
			if ctx.Err() != nil {
				break
			}
			ip := net.IPv4(base[0], base[1], base[2]+byte(b), byte(h)).To4()
			slots <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() { <-slots; wg.Done() }()
				c, cancel := context.WithTimeout(ctx, 3*time.Second)
				names, _ := scanLookupPTR(c, ip.String())
				cancel()
				s.set(run, func(st *RealityScanState) { st.Done++ })
				if ip.Equal(self) {
					return
				}
				for _, n := range names {
					for _, d := range sitesOfHost(n, ip) {
						add(d)
					}
				}
			}()
		}
	}
	wg.Wait()
}

// sitesOfHost guesses websites from a host's reverse name. Names a provider
// made from the address say nothing and are skipped.
func sitesOfHost(name string, ip net.IP) []string {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if !domainPattern.MatchString(name) || genericHost(name, ip) {
		return nil
	}
	root, err := publicsuffix.EffectiveTLDPlusOne(name)
	if err != nil {
		return nil
	}
	out := []string{"www." + root, root}
	if name != root && name != out[0] {
		out = append(out, name)
	}
	return out
}

func genericHost(name string, ip net.IP) bool {
	a, b := strconv.Itoa(int(ip[2])), strconv.Itoa(int(ip[3]))
	for _, sep := range []string{".", "-", "_"} {
		if strings.Contains("."+name, "."+b+sep+a+sep) || strings.Contains(name, a+sep+b+".") || strings.Contains(name, a+sep+b+"-") {
			return true
		}
	}
	for _, w := range []string{"your-server.de", "clients.", "static.", "dynamic", "rev.", "reverse", "in-addr", "amazonaws", "googleusercontent", "vultrusercontent", "contaboserver", "linodeusercontent", "ip-", "unassigned"} {
		if strings.Contains(name, w) {
			return true
		}
	}
	return false
}

// knock connects to each address of the /24, slowly, and reads the names in
// the certificate it shows.
func (s *realityScanner) knock(ctx context.Context, run int, self net.IP, add func(string)) {
	s.set(run, func(st *RealityScanState) { st.Total += 253 })
	var wg sync.WaitGroup
	for h := 1; h < 255; h++ {
		ip := net.IPv4(self[0], self[1], self[2], byte(h)).To4()
		if ip.Equal(self) {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(scanGap):
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer s.set(run, func(st *RealityScanState) { st.Done++ })
			c, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			conn, err := scanDial(c, "tcp4", net.JoinHostPort(ip.String(), "443"))
			if err != nil {
				return
			}
			defer conn.Close()
			// only the names are read here; the site is checked properly later
			tc := tls.Client(conn, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}})
			if tc.HandshakeContext(c) != nil {
				return
			}
			certs := tc.ConnectionState().PeerCertificates
			if len(certs) == 0 {
				return
			}
			for i, n := range certs[0].DNSNames {
				if i == 4 {
					break
				}
				n = strings.ToLower(n)
				if bare, ok := strings.CutPrefix(n, "*."); ok {
					add("www." + bare)
					n = bare
				}
				add(n)
			}
		}()
	}
	wg.Wait()
}

// measureTarget checks a site the way REALITY will use it.
func measureTarget(ctx context.Context, domain string, port int, self net.IP, asn string) RealityTarget {
	t := RealityTarget{Domain: domain, Port: port, Names: []string{domain}, Paths: []string{}}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	ips, err := scanLookupIP(ctx, domain)
	if err != nil || len(ips) == 0 {
		t.Reason = "noAddress"
		return t
	}
	ip := ips[0].To4()
	if ip == nil {
		t.Reason = "noAddress"
		return t
	}
	t.IP = ip.String()
	if ip.Equal(self) {
		t.Reason = "itself" // the server would call itself for ever
		return t
	}
	if !isPublicIPv4(ip) && scanRoots == nil {
		t.Reason = "noAddress"
		return t
	}
	start := time.Now()
	conn, err := scanDial(ctx, "tcp4", net.JoinHostPort(t.IP, strconv.Itoa(port)))
	if err != nil {
		t.Reason = "noAnswer"
		return t
	}
	t.RTT = max(int(time.Since(start).Milliseconds()), 1)
	tc := tls.Client(conn, &tls.Config{ServerName: domain, RootCAs: scanRoots, NextProtos: []string{"h2", "http/1.1"}})
	err = tc.HandshakeContext(ctx)
	cs := tc.ConnectionState()
	conn.Close()
	if err != nil {
		t.Reason = "badCert"
		var ce *tls.CertificateVerificationError
		if !errors.As(err, &ce) {
			t.Reason = "noTLS"
		}
		return t
	}
	t.TLS13 = cs.Version == tls.VersionTLS13
	t.H2 = cs.NegotiatedProtocol == "h2"
	t.PQ = cs.CurveID == tls.X25519MLKEM768
	t.X25519 = t.PQ || cs.CurveID == tls.X25519
	for _, c := range cs.PeerCertificates {
		t.CertLen += len(c.Raw)
	}
	t.OK = t.TLS13 && t.H2 && t.X25519
	switch {
	case !t.TLS13:
		t.Reason = "noTLS13"
	case !t.H2:
		t.Reason = "noH2"
	case !t.X25519:
		t.Reason = "noX25519"
	}
	// both spellings of a name are fine if the certificate has them
	other := "www." + domain
	if bare, ok := strings.CutPrefix(domain, "www."); ok {
		other = bare
	}
	if domainPattern.MatchString(other) && cs.PeerCertificates[0].VerifyHostname(other) == nil {
		if o, err := scanLookupIP(ctx, other); err == nil && len(o) > 0 && o[0].Equal(ip) {
			t.Names = append(t.Names, other)
		}
	}
	if t.OK {
		readSite(ctx, &t)
	}
	if t.CDN && t.OK {
		t.OK, t.Reason = false, "cloudflare"
	}
	if self != nil {
		if self.Mask(net.CIDRMask(24, 32)).Equal(ip.Mask(net.CIDRMask(24, 32))) {
			t.Near = "block"
		}
		if a, name, _, _ := networkOf(ctx, t.IP); a != "" {
			t.Net = name
			if t.Near == "" && a == asn {
				t.Near = "net"
			}
		}
	}
	t.Score = scoreTarget(t)
	return t
}

func scoreTarget(t RealityTarget) int {
	if !t.OK {
		return 0
	}
	n := 40
	switch t.Near {
	case "block":
		n += 30
	case "net":
		n += 25
	}
	if t.PQ {
		n += 10
	}
	if t.CertLen > 3500 {
		n += 5 // room for a post-quantum signature
	}
	if t.Moved == "" {
		n += 7
	}
	n += max(0, 8-t.RTT/12)
	return min(n, 100)
}

var sitePath = regexp.MustCompile(`(?:href|src|action)=["'](/[^"'\s<>\\]{1,60})["']`)

// readSite opens the front page over the same address: where it leads, who
// serves it, and a few real paths.
func readSite(ctx context.Context, t *RealityTarget) {
	tr := &http.Transport{
		Proxy:             nil,
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{ServerName: t.Domain, RootCAs: scanRoots},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return scanDial(ctx, "tcp4", net.JoinHostPort(t.IP, strconv.Itoa(t.Port)))
		},
	}
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+net.JoinHostPort(t.Domain, strconv.Itoa(t.Port))+"/", nil)
	if err != nil {
		return
	}
	req.Host = t.Domain
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36")
	resp, err := c.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	t.CDN = strings.EqualFold(resp.Header.Get("Server"), "cloudflare") || resp.Header.Get("Cf-Ray") != ""
	if loc, err := resp.Location(); err == nil {
		if h := strings.ToLower(loc.Hostname()); h != "" && h != t.Domain {
			t.Moved = h
		} else if p := loc.EscapedPath(); len(p) > 1 && len(p) < 60 {
			t.Paths = append(t.Paths, p)
		}
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 300<<10))
	have := map[string]bool{}
	for _, m := range sitePath.FindAllStringSubmatch(string(body), -1) {
		u, err := url.Parse(m[1])
		if err != nil || u.Host != "" || len(u.Path) < 2 || strings.HasPrefix(m[1], "//") {
			continue
		}
		if p := u.EscapedPath(); !have[p] {
			have[p] = true
			t.Paths = append(t.Paths, p)
		}
		if len(t.Paths) >= 24 {
			break
		}
	}
}
