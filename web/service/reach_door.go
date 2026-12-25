package service

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"
)

// "Nobody knocked" is worth something only when a knock would be heard. So the
// panel knocks on its own REALITY inbound now and then, from this very server,
// with the right name and no key, and listens whether the core tells.
type doorChecker struct {
	mu      sync.Mutex
	busy    bool
	waiting map[uint16]chan struct{}
	core    *xray.Process // the core that was checked
	at      time.Time
	well    bool
	failed  int
}

var doorTest = &doorChecker{waiting: map[uint16]chan struct{}{}}

const doorEvery = time.Hour

func (d *doorChecker) heard(port uint16) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.waiting[port]
	if ok {
		close(c)
		delete(d.waiting, port)
	}
	return ok
}

// state is the last result; the time is zero before there is any.
func (d *doorChecker) state() (time.Time, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.core != p || !d.well && d.failed < 3 { // once can be bad luck
		return time.Time{}, false
	}
	return d.at, d.well
}

func (d *doorChecker) round(now time.Time) {
	if !hearsStrangers() || p.GetUptime() < 20 {
		return
	}
	d.mu.Lock()
	wait := doorEvery
	if d.failed > 0 {
		wait = time.Minute * time.Duration(min(d.failed, 30))
	}
	if d.busy || d.core == p && now.Sub(d.at) < wait {
		d.mu.Unlock()
		return
	}
	d.busy = true
	d.mu.Unlock()
	core, well := p, false
	var in []model.Inbound
	database.GetDB().Where("enable = ? AND stream_settings LIKE ?", true, `%"reality"%`).Order("id").Limit(5).Find(&in)
	for i := range in {
		if well = d.knock(&in[i]); well {
			break
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.busy = false
	if d.core != core {
		d.failed = 0
	}
	d.core, d.at = core, now
	if d.well = well; well {
		d.failed = 0
	} else {
		d.failed++
	}
}

func (d *doorChecker) knock(in *model.Inbound) bool {
	var s struct {
		Reality struct {
			ServerNames []string `json:"serverNames"`
		} `json:"realitySettings"`
		TCP struct {
			Proxy bool `json:"acceptProxyProtocol"`
		} `json:"tcpSettings"`
		Sockopt struct {
			Proxy bool `json:"acceptProxyProtocol"`
		} `json:"sockopt"`
	}
	if json.Unmarshal([]byte(in.StreamSettings), &s) != nil {
		return false
	}
	name := ""
	for _, n := range s.Reality.ServerNames {
		if n != "" && !strings.Contains(n, "*") {
			name = n
			break
		}
	}
	host := strings.TrimSpace(in.Listen)
	if strings.HasPrefix(host, "/") || strings.HasPrefix(host, "@") {
		return false // a socket file has no door to the outside
	}
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(in.Port)), 3*time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	from := uint16(c.LocalAddr().(*net.TCPAddr).Port)
	ear := make(chan struct{})
	d.mu.Lock()
	d.waiting[from] = ear
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.waiting, from)
		d.mu.Unlock()
	}()
	_ = c.SetDeadline(time.Now().Add(6 * time.Second))
	if s.TCP.Proxy || s.Sockopt.Proxy {
		fmt.Fprintf(c, "PROXY TCP4 127.0.0.1 127.0.0.1 %d %d\r\n", from, in.Port)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	// what answers is the site the inbound hides behind; nothing is sent to it
	_ = tls.Client(c, &tls.Config{ServerName: name, InsecureSkipVerify: true}).HandshakeContext(ctx)
	c.Close()
	select {
	case <-ear:
		return true
	case <-time.After(8 * time.Second):
		return false
	}
}
