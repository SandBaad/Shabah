package reachobserver

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// A fixed node total. No event fields or free-form strings.
type Batch struct {
	Version                 int
	Minute                  int64
	Starts, Failures        *int
	Eligible, Early, Linked int
	Packet, Reader, Missing bool
	Drops                   int64
	Service                 *ServiceSignal `json:",omitempty"`
}

// Nodes send only these two bits of service evidence. The baseline, timing,
// reset totals, reason and source groups are local.
type ServiceSignal struct {
	Covered, Disruption bool
}
type Answer struct {
	Version int `json:",omitempty"`
	Minute  int64
	Code    int
}

func aggregate(r Report) Batch {
	h := r.Health
	// V2 requires at least one eligible close for the disruption bit.
	// With timing-only observations retain the warning locally. A remote
	// analyzer sees incomplete evidence, never a clean packet minute.
	return Batch{
		Version: 2, Minute: r.Minute, Starts: r.Flows, Failures: r.Rejections,
		Eligible: r.Eligible, Early: r.Early, Linked: r.Partial + r.Full,
		Packet: h.Packet, Reader: h.Xray && !h.Unconfirmed,
		Missing: r.Incomplete || !r.Service.PacketCovered || r.Visibility != "both" || r.Flows == nil || r.Rejections == nil,
		Drops:   h.QueueDrops + h.UpstreamDrops + h.Capture.Loss + h.Capture.Drops,
		Service: &ServiceSignal{Covered: r.Service.PacketCovered, Disruption: r.Service.Disruption && r.Eligible > 0},
	}
}

// Only downgrade by explicit operator choice. An old analyzer cannot
// distinguish sparse failures or a change in response time.
func (b Batch) legacy() Batch {
	b.Version = 1
	b.Service = nil
	return b
}
func (b Batch) empty() bool {
	return (b.Starts == nil || *b.Starts == 0) && (b.Failures == nil || *b.Failures == 0) && b.Minute%15 != 0
}
func (b Batch) valid(now int64) bool {
	switch b.Version {
	case 1:
		if b.Service != nil {
			return false
		}
	case 2:
		if b.Service == nil || b.Service.Covered && (!b.Packet || b.Starts == nil || *b.Starts != b.Eligible) ||
			b.Service.Disruption && (!b.Packet || b.Eligible == 0) ||
			!b.Missing && (!b.Service.Covered || !b.Reader || b.Failures == nil) {
			return false
		}
	default:
		return false
	}
	if b.Minute >= now || b.Minute < now-5 || b.Drops < 0 || b.Early < 0 || b.Early > b.Eligible || b.Linked < 0 {
		return false
	}
	for j, n := range []*int{b.Starts, b.Failures} {
		if n != nil && (*n < 0 || *n > maxFlows || j == 1 && *n > 16384) {
			return false
		}
	}
	return (b.Starts != nil && b.Eligible <= *b.Starts || b.Starts == nil && b.Eligible == 0) && (b.Failures != nil && b.Linked <= *b.Failures || b.Failures == nil && b.Linked == 0)
}
func tlsConfig(dir string, server bool) (*tls.Config, error) {
	role := "collector"
	if server {
		role = "analyzer"
	}
	cert, e := tls.LoadX509KeyPair(filepath.Join(dir, role+".pem"), filepath.Join(dir, role+".key"))
	if e != nil {
		return nil, e
	}
	raw, e := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if e != nil {
		return nil, e
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		return nil, incompatible
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, SessionTicketsDisabled: true}
	if server {
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
		cfg.ClientCAs = pool
		cfg.VerifyConnection = func(c tls.ConnectionState) error {
			if len(c.PeerCertificates) == 0 {
				return incompatible
			}
			return c.PeerCertificates[0].VerifyHostname("collector.invalid")
		}
	} else {
		cfg.RootCAs = pool
		cfg.ServerName = "analyzer.invalid"
	}
	return cfg, nil
}
func private(ep string) bool {
	a, e := netip.ParseAddrPort(ep)
	return e == nil && a.Port() != 0 && (a.Addr().IsLoopback() || a.Addr().IsPrivate())
}

type metered struct {
	net.Conn
	n int
}

func (c *metered) Read(p []byte) (int, error)  { n, e := c.Conn.Read(p); c.n += n; return n, e }
func (c *metered) Write(p []byte) (int, error) { n, e := c.Conn.Write(p); c.n += n; return n, e }
func decode(r io.Reader, dst any) error {
	buf := make([]byte, 0, 512)
	var a [1]byte
	for len(buf) < 512 {
		if _, e := io.ReadFull(r, a[:]); e != nil {
			return e
		}
		if a[0] == '\n' {
			d := json.NewDecoder(bytes.NewReader(buf))
			d.DisallowUnknownFields()
			if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
				return incompatible
			}
			return nil
		}
		buf = append(buf, a[0])
	}
	return incompatible
}
func exchange(ep string, cfg *tls.Config, b Batch) (Answer, int, int, error) {
	var a Answer
	conn, e := net.DialTimeout("tcp", ep, time.Second)
	if e != nil {
		return a, 0, 0, e
	}
	c := &metered{Conn: conn}
	defer conn.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	client := tls.Client(c, cfg)
	payload, _ := json.Marshal(b)
	if _, e = client.Write(append(payload, '\n')); e == nil {
		e = decode(client, &a)
	}
	client.Close()
	if e != nil || a.Minute != b.Minute || !a.forVersion(b.Version) || a.Code < 1 || a.Code > 3 {
		return Answer{}, c.n, len(payload) + 1, incompatible
	}
	return a, c.n, len(payload) + 1, nil
}

func (a Answer) forVersion(version int) bool {
	return version == 1 && a.Version == 0 || version == 2 && a.Version == 2
}

func (b Batch) advice() Answer {
	ans := Answer{Minute: b.Minute, Code: 1}
	if b.Version == 2 {
		ans.Version = 2
		if !b.Service.Covered {
			ans.Code = 2
			return ans
		}
		if b.Service.Disruption {
			// A packet warning remains actionable with missing rejection data.
			ans.Code = 3
			return ans
		}
	}
	// Only v1 lacks a local packet verdict. Recomputing the rule for
	// v2 would reintroduce warnings suppressed during maintenance.
	legacyWarning := b.Version == 1 && b.Eligible >= 5 && 2*b.Early >= b.Eligible
	if b.Missing || !b.Packet || !b.Reader {
		ans.Code = 2
	} else if legacyWarning || (b.Failures != nil && *b.Failures >= 5) {
		ans.Code = 3
	}
	return ans
}

type batchKey struct {
	minute  int64
	version int
}
type analyzer struct{ seen map[batchKey]Answer }

func (a *analyzer) handle(c net.Conn, cfg *tls.Config) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	link := tls.Server(c, cfg)
	defer link.Close()
	var b Batch
	now := time.Now().Unix() / 60
	if decode(link, &b) != nil || !b.valid(now) {
		return
	}
	for k := range a.seen {
		if k.minute < now-5 {
			delete(a.seen, k)
		}
	}
	key := batchKey{b.Minute, b.Version}
	ans, ok := a.seen[key]
	if !ok {
		ans = b.advice()
		a.seen[key] = ans
	}
	json.NewEncoder(link).Encode(ans)
}
func serve(ep, dir string) {
	require(private(ep))
	cfg, e := tlsConfig(dir, true)
	require(e == nil)
	l, e := net.Listen("tcp", ep)
	require(e == nil)
	defer l.Close()
	a := analyzer{map[batchKey]Answer{}}
	for {
		c, e := l.Accept()
		if e != nil {
			return
		}
		a.handle(c, cfg)
	}
}

type link struct {
	legacy      bool
	queue       chan Batch
	last        atomic.Pointer[Answer]
	lost, bytes atomic.Int64
}

func connect(ep, dir string, version int) *link {
	require(version == 1 || version == 2)
	return connectContext(context.Background(), ep, dir, version)
}
func connectContext(ctx context.Context, ep, dir string, version int) *link {
	if ep == "" {
		return nil
	}
	l := &link{legacy: version == 1, queue: make(chan Batch, 4)}
	go func() {
		for {
			var b Batch
			select {
			case <-ctx.Done():
				return
			case b = <-l.queue:
			}
			if ctx.Err() != nil {
				return
			}
			success := false
			for i := range 3 {
				if !private(ep) || !b.valid(time.Now().Unix()/60) {
					break
				}
				cfg, e := tlsConfig(dir, false)
				if e == nil {
					ans, n, _, e := exchange(ep, cfg, b)
					l.bytes.Add(int64(n))
					if e == nil && b.valid(time.Now().Unix()/60) {
						l.last.Store(&ans)
						success = true
						break
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second << i):
				}
			}
			if !success {
				l.lost.Add(1)
			}
		}
	}()
	return l
}
func (l *link) submit(r *Report) {
	if l == nil {
		r.Remote = "disabled"
		return
	}
	b := aggregate(*r)
	if l.legacy {
		b = b.legacy()
	}
	r.RemoteVersion = b.Version
	if b.empty() {
		r.Remote = "quiet"
		return
	}
	r.Remote = "stale"
	select {
	case l.queue <- b:
	default:
		l.lost.Add(1)
	}
}
func (l *link) refresh(v *View) {
	if l == nil {
		return
	}
	v.RemoteDrops = l.lost.Load()
	v.TLSBytes = l.bytes.Load()
	a := l.last.Load()
	for j := range v.Recent {
		r := &v.Recent[j]
		if r.Remote == "quiet" {
			continue
		}
		if time.Now().Unix()/60-r.Minute > 5 {
			r.Remote = "stale"
		} else if a != nil && a.Minute == r.Minute && a.forVersion(r.RemoteVersion) {
			r.Remote = []string{"", "no rule triggered", "limited visibility", "review indicators"}[a.Code]
		}
	}
}
func sendOnce(ep, dir string) {
	require(private(ep))
	cfg, e := tlsConfig(dir, false)
	require(e == nil)
	var b Batch
	require(decode(os.Stdin, &b) == nil)
	ans, n, p, e := exchange(ep, cfg, b)
	require(e == nil)
	fmt.Printf("{\"code\":%d,\"tls_bytes\":%d,\"payload_bytes\":%d}\n", ans.Code, n, p)
}
