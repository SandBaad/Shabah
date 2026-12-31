package service

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"net"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/xray"

	"golang.org/x/net/icmp"
)

// The core process that keeps one tunnel's ways ready.

type obj = map[string]any

const (
	wayBusy   = "busy"   // its port is taken by something else on the entry
	wayNoICMP = "noICMP" // this server gives no access to ping packets
)

// findCovers checks the known sites the way REALITY will use them.
func findCovers() []string {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out []string
	)
	slots := make(chan struct{}, 6)
	for _, name := range coverNames {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			t := measureTarget(context.Background(), name, 443, nil, "")
			if !t.OK || t.Moved != "" || t.CertLen < 1500 || t.RTT > 1500 {
				return
			}
			mu.Lock()
			out = append(out, name)
			mu.Unlock()
		}()
	}
	wg.Wait()
	slices.Sort(out)
	return out
}

// coverTarget is where the entry borrows a site's handshake.
var coverTarget = func(name string) string { return net.JoinHostPort(name, "443") }

func wayStream(w WaySpec, entry bool, remote string) obj {
	switch w.Kind {
	case wayCover:
		r := obj{"serverName": w.Name, "fingerprint": "chrome", "password": w.Pub, "shortId": w.Short}
		if entry {
			r = obj{"target": coverTarget(w.Name), "serverNames": []string{w.Name}, "privateKey": w.Priv, "shortIds": []string{w.Short}}
		}
		return obj{"network": "raw", "security": "reality", "realitySettings": r}
	case wayQuic:
		t := obj{"serverName": wayCertName, "alpn": []string{"h3"}, "pinnedPeerCertSha256": w.Sum}
		if entry {
			t = obj{"alpn": []string{"h3"}, "certificates": []obj{{"certificate": splitPEM(w.Cert), "key": splitPEM(w.Key)}}}
		}
		return obj{"network": "hysteria", "security": "tls", "tlsSettings": t,
			"hysteriaSettings": obj{"version": 2, "auth": w.ID},
			"finalmask": obj{
				"udp":        []obj{{"type": "salamander", "settings": obj{"password": w.Secret, "packetSize": "700-1300"}}},
				"quicParams": obj{"congestion": "bbr", "keepAlivePeriod": 10, "maxIdleTimeout": 30},
			}}
	}
	masks := []obj{{"type": "mkcp-legacy", "settings": obj{"value": w.Secret}}}
	mtu := 1300
	if w.Kind == wayCall {
		masks = append([]obj{{"type": "mkcp-legacy", "settings": obj{"header": "srtp"}}}, masks...)
	} else {
		ips := obj{}
		if entry {
			ips["ips"] = []string{remote} // only the exit's own questions
		}
		masks = append(masks, obj{"type": "xicmp", "settings": ips})
		mtu = 1200
	}
	return obj{"network": "kcp", "finalmask": obj{"udp": masks},
		"kcpSettings": obj{"mtu": mtu, "tti": 20, "uplinkCapacity": 100, "downlinkCapacity": 100, "cwndMultiplier": 2, "maxSendingWindow": 4 << 20}}
}

// wayCoreConfig is the whole configuration of a tunnel's core. On the entry,
// door is the local port the panel hands connections in at; the user name
// says which way they take.
func wayCoreConfig(c CarrySpec, door int, pass string) ([]byte, error) {
	in, out, rules := []obj{}, []obj{}, []obj{}
	if c.Side == "entry" {
		out = append(out, obj{"protocol": "blackhole", "tag": "no"})
		accounts := []obj{}
		for _, w := range c.Ways {
			client := obj{"id": w.ID, "reverse": obj{"tag": "to-" + w.Kind}}
			dec := "none"
			switch w.Kind {
			case wayCover:
				client["flow"] = "xtls-rprx-vision"
			case wayCall, wayPing:
				dec = w.Priv
			}
			port := w.Port
			if port == 0 {
				port = 1 // ping has no ports; the core wants one all the same
			}
			in = append(in, obj{"listen": "0.0.0.0", "port": port, "protocol": "vless", "tag": "way-" + w.Kind,
				"settings": obj{"clients": []obj{client}, "decryption": dec}, "streamSettings": wayStream(w, true, c.Remote)})
			accounts = append(accounts, obj{"user": w.Kind, "pass": pass})
			rules = append(rules, obj{"type": "field", "inboundTag": []string{"door"}, "user": []string{w.Kind}, "outboundTag": "to-" + w.Kind})
		}
		in = append(in, obj{"listen": "127.0.0.1", "port": door, "protocol": "socks", "tag": "door",
			"settings": obj{"auth": "password", "accounts": accounts, "udp": false}})
	} else {
		// what comes in by a way leads to this end of the tunnel and nowhere else
		out = append(out, obj{"protocol": "blackhole", "tag": "no"},
			obj{"protocol": "freedom", "tag": "here", "settings": obj{"finalRules": []obj{{"action": "allow", "ip": []string{c.Exit}}, {"action": "block"}}}})
		tags := []string{}
		for _, w := range c.Ways {
			tags = append(tags, "from-"+w.Kind)
			port := w.Port
			if port == 0 {
				port = 1
			}
			s := obj{"address": c.Remote, "port": port, "id": w.ID, "encryption": "none", "reverse": obj{"tag": "from-" + w.Kind}}
			switch w.Kind {
			case wayCover:
				s["flow"] = "xtls-rprx-vision"
			case wayCall, wayPing:
				s["encryption"] = w.Pub
			}
			out = append(out, obj{"protocol": "vless", "tag": "way-" + w.Kind, "settings": s, "streamSettings": wayStream(w, false, c.Remote)})
		}
		rules = append(rules, obj{"type": "field", "inboundTag": tags, "ip": []string{c.Exit}, "outboundTag": "here"})
	}
	return json.Marshal(obj{"log": obj{"loglevel": "none", "access": "none"}, "inbounds": in, "outbounds": out,
		"routing": obj{"domainStrategy": "AsIs", "rules": rules}})
}

// wayUsable tells why a way cannot run on this entry, or "".
var wayUsable = func(w WaySpec) string {
	addr := ":" + strconv.Itoa(w.Port)
	switch w.Kind {
	case wayCover:
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return wayBusy
		}
		l.Close()
	case wayQuic, wayCall:
		l, err := net.ListenPacket("udp", addr)
		if err != nil {
			return wayBusy
		}
		l.Close()
	case wayPing:
		return pingUsable()
	}
	return ""
}

// pingUsable: the core listens for both kinds of ping or for none.
var pingUsable = func() string {
	for _, a := range [][2]string{{"ip4:icmp", "0.0.0.0"}, {"ip6:ipv6-icmp", "::"}} {
		l, err := icmp.ListenPacket(a[0], a[1])
		if err != nil {
			return wayNoICMP
		}
		l.Close()
	}
	return ""
}

var wayBinary = xray.GetBinaryPath // the core to run; another one in tests

// wayCore runs one tunnel's core and starts it again when it ends.
type wayCore struct {
	began  atomic.Int64 // when the program was last started
	end    atomic.Pointer[context.CancelFunc]
	cancel context.CancelFunc
	done   chan struct{}
	pid    atomic.Int64
}

// corePids lists the cores this panel runs: the one for clients and the tunnels'.
func corePids() []int {
	out := []int{}
	if p != nil {
		if pid := p.Pid(); pid > 0 {
			out = append(out, pid)
		}
	}
	for _, c := range carries.all() {
		c.mu.Lock()
		core := c.core
		c.mu.Unlock()
		if core != nil && core.pid.Load() > 0 {
			out = append(out, int(core.pid.Load()))
		}
	}
	return out
}

func startWayCore(conf []byte, name string) *wayCore {
	ctx, cancel := context.WithCancel(context.Background())
	c := &wayCore{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(c.done)
		for wait := time.Second; ; {
			run, stop := context.WithCancel(ctx)
			cmd := exec.CommandContext(run, wayBinary(), "run", "-c", "stdin:")
			cmd.Stdin = bytes.NewReader(conf) // keys never touch the disk
			cmd.Env = append(cmd.Environ(), "GOGC=50")
			dieWithPanel(cmd)
			cmd.WaitDelay = 3 * time.Second
			var said bytes.Buffer
			cmd.Stdout = &tail{b: &said}
			start := time.Now()
			err := cmd.Start()
			if err == nil {
				c.pid.Store(int64(cmd.Process.Pid))
				c.began.Store(start.UnixNano())
				c.end.Store(&stop)
				err = cmd.Wait()
				c.pid.Store(0)
			}
			asked := run.Err() != nil
			stop()
			if ctx.Err() != nil {
				return
			}
			if asked {
				continue
			}
			if time.Since(start) > time.Minute {
				wait = time.Second
			}
			logger.Warningf("tunnels: the core of %s ended (%v), again in %s: %s", name, err, wait, lastSaid(said.Bytes()))
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(wait*2, 2*time.Minute)
		}
	}()
	return c
}

// again ends the program; it is started anew at once.
func (c *wayCore) again() {
	if end := c.end.Load(); end != nil {
		(*end)()
	}
}

func (c *wayCore) stop() {
	if c == nil {
		return
	}
	c.cancel()
	<-c.done
}

// tail keeps the last few lines a program said.
type tail struct{ b *bytes.Buffer }

func (t *tail) Write(p []byte) (int, error) {
	if t.b.Len() > 8<<10 {
		t.b.Next(t.b.Len() - 2<<10)
	}
	return t.b.Write(p)
}

func lastSaid(s []byte) string {
	lines := bytes.Split(bytes.TrimSpace(s), []byte("\n"))
	l := lines[len(lines)-1]
	if len(l) > 300 {
		l = l[len(l)-300:]
	}
	return string(l)
}

func newDoorPass() string { return hex.EncodeToString(randomBytes(12)) }
