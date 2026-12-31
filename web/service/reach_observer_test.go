package service

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database/model"
	obs "github.com/alireza0/x-ui/internal/reachobserver"
	"github.com/alireza0/x-ui/xray"
)

func TestObserverListenerScope(t *testing.T) {
	addrs := []netip.Addr{netip.MustParseAddr("192.0.2.9"), netip.MustParseAddr("2001:db8::9")}
	in := func(listen string, port int, stream string) model.Inbound {
		return model.Inbound{Listen: listen, Port: port, StreamSettings: stream}
	}
	const tcp = `{"security":"reality","network":"tcp"}`
	for name, tc := range map[string]struct {
		in   []model.Inbound
		want string
	}{
		"everywhere":    {[]model.Inbound{in("", 443, tcp)}, "eth0 192.0.2.9:443,[2001:db8::9]:443"},
		"IPv4 only":     {[]model.Inbound{in("0.0.0.0", 443, tcp)}, "eth0 192.0.2.9:443"},
		"one address":   {[]model.Inbound{in("192.0.2.9", 443, tcp)}, "eth0 192.0.2.9:443"},
		"several":       {[]model.Inbound{in("0.0.0.0", 443, tcp), in("0.0.0.0", 8443, `{"security":"reality","network":"xhttp"}`)}, "eth0 192.0.2.9:443,192.0.2.9:8443"},
		"behind others": {[]model.Inbound{in("127.0.0.1", 443, tcp)}, ""},
		"another":       {[]model.Inbound{in("", 443, `{"security":"tls"}`), in("", 444, `{"security":"reality","network":"kcp"}`), in("", 445, "{")}, ""},
		"none":          {nil, ""},
	} {
		if got := observerListen(tc.in, "eth0", addrs); got != tc.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	var many []model.Inbound
	for i := range 20 {
		many = append(many, in("", 1000+i, tcp))
	}
	if got := observerListen(many, "eth0", addrs); strings.Count(got, ",") != 7 {
		t.Errorf("%q", got)
	}
	if observerListen(many, "", nil) != "" {
		t.Error("no card")
	}
}

func TestLearningIsKept(t *testing.T) {
	newTestDB(t)
	dir := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", dir)
	if reachLearns() || panelObserverOptions().StateDir != "" {
		t.Fatal("on by itself")
	}
	if err := SetReachLearn(true); err != nil || !reachLearns() {
		t.Fatal(err)
	}
	opt := panelObserverOptions()
	if fi, err := os.Stat(opt.StateDir); err != nil || fi.Mode().Perm() != 0o700 || !opt.History {
		t.Fatal("no private place", opt.StateDir, err)
	}
	if v := ReachView("en-US"); !v.Learn.On || v.Learn.Short != "learning" || v.Learn.Need != 250 {
		t.Fatalf("%+v", v.Learn)
	}
	if err := SetReachLearn(false); err != nil || reachLearns() {
		t.Fatal(err)
	}
}

func TestObserverPanelLifecycle(t *testing.T) {
	newTestDB(t)
	t.Setenv("SHABAH_REACH_OBSERVER", "")
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	opts := obs.Options{Scope: func() obs.Scope { return obs.Scope{PID: 7, Reader: true, Sensor: "off"} }}
	observerControl.start(ctx, opts)
	defer func() {
		stop()
		observerControl.mu.Lock()
		observerControl.active.Swap(nil).Stop()
		observerControl.ctx = nil
		observerControl.mu.Unlock()
	}()
	old := observerControl.active.Load()
	if old == nil {
		t.Fatal("not started")
	}
	// No background database consumer in this test. Drain only the synthetic knock.
	defer func() {
		select {
		case <-knocks:
		default:
		}
	}()
	ch := make(chan struct{})
	doorTest.mu.Lock()
	doorTest.waiting[34123] = ch
	doorTest.mu.Unlock()
	now := time.Now().UnixMilli()
	xray.OnStranger("192.0.2.3:34123", "authentication failed", now, true)
	select {
	case <-ch:
	default:
		t.Fatal("self-check not acknowledged")
	}
	xray.OnStranger("127.0.0.1:34125", "authentication failed", now, true)
	xray.OnStranger("192.0.2.3:34124", "server name mismatch: private-canary", now, true)
	deadline := time.Now().Add(5 * time.Second)
	for !old.Status().Health.RecentDelivery && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	s := ReachObserverStatus()
	data, _ := json.Marshal(s)
	if !s.Enabled || s.Sensor != "off" || s.Health.Packet || !s.Health.RecentDelivery || s.Received != 1 || strings.Contains(string(data), "192.0.2.") || strings.Contains(string(data), "canary") {
		t.Fatal("tap, self-test or redaction failed", s.Received)
	}
	if err := SetReach(false); err != nil || ReachObserverStatus().Enabled || old.Status().Enabled {
		t.Fatal("disable")
	}
	if err := SetReach(true); err != nil || !ReachObserverStatus().Enabled {
		t.Fatal("enable")
	}
	next, cancel := context.WithCancel(context.Background())
	defer cancel()
	observerControl.start(next, opts)
	stop()
	if observerControl.refresh(ctx) || !observerControl.refresh(next) || !ReachObserverStatus().Enabled {
		t.Fatal("old server controlled replacement")
	}
	cancel()
	if ReachObserverStatus().Enabled {
		t.Fatal("cancel")
	}
}
