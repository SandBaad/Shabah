package service

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	obs "github.com/alireza0/x-ui/internal/reachobserver"
)

// The panel owns the lifetime. The writer reads just one atomic pointer.
// A cancelled instance cannot turn off a replacement after a panel reload.
type observerManager struct {
	mu      sync.Mutex
	ctx     context.Context
	options obs.Options
	active  atomic.Pointer[obs.Observer]
}

var observerControl observerManager

func (m *observerManager) start(ctx context.Context, opt obs.Options) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active.Swap(nil).Stop()
	m.ctx, m.options = ctx, opt
	m.update(ReachOn())
	context.AfterFunc(ctx, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.ctx == ctx {
			m.active.Swap(nil).Stop()
			m.ctx = nil
		}
	})
}

func (m *observerManager) update(on bool) {
	if !on || m.ctx == nil || m.ctx.Err() != nil || os.Getenv("SHABAH_REACH_OBSERVER") == "off" {
		m.active.Swap(nil).Stop()
	} else if m.active.Load() == nil {
		m.active.Store(obs.Start(m.ctx, m.options))
	}
}

func (m *observerManager) refresh(ctx context.Context) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx != ctx || ctx.Err() != nil {
		return false
	}
	on := ReachOn()
	m.update(on)
	return on
}

// ReachObserverStatus is available only through the authenticated Reach group.
func ReachObserverStatus() obs.Status {
	return observerControl.active.Load().Status()
}

// SetReachLearn turns the packet part on or off. Without it the models have
// nothing to learn from.
func SetReachLearn(on bool) error {
	m := &observerControl
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := (&SettingService{}).setString("reachLearn", strconv.FormatBool(on)); err != nil {
		return err
	}
	m.active.Swap(nil).Stop()
	m.options = panelObserverOptions()
	m.update(ReachOn())
	return nil
}

func reachLearns() bool {
	on, _ := (&SettingService{}).getBool("reachLearn")
	return on
}

func panelObserverOptions() obs.Options {
	want := reachLearns()
	opt := obs.Options{
		Tap:      os.Getenv("SHABAH_REACH_TAP"),
		StateDir: os.Getenv("SHABAH_REACH_DIR"),
		Model:    os.Getenv("SHABAH_REACH_MODEL"),
		Remote:   os.Getenv("SHABAH_REACH_ANALYZER"),
		Certs:    os.Getenv("SHABAH_REACH_CERTS"),
		Capture:  obs.Sensor,
	}
	if want && opt.StateDir == "" {
		// what was learned survives a restart. Counts by the minute, nothing else
		if dir, err := filepath.Abs(filepath.Join(config.GetDBFolderPath(), "reach")); err == nil && os.MkdirAll(dir, 0o700) == nil && os.Chmod(dir, 0o700) == nil {
			opt.StateDir = dir
		}
	}
	opt.History = opt.StateDir != ""
	var listen string
	var listenAt time.Time
	opt.Scope = func() obs.Scope {
		r := obs.Scope{Sensor: "off"}
		if want {
			r.Sensor = "waiting"
		}
		// Do not wait behind starting/stopping Xray, or keep capturing when
		// scope can no longer be established.
		if !lock.TryLock() {
			return r
		}
		defer lock.Unlock()
		if p == nil || p.Pid() == 0 {
			return r
		}
		r.PID = p.Pid()
		r.Reader = p.ObservesRejections()
		at, well := doorTest.state()
		r.Verified = well && time.Since(at) < doorEvery+10*time.Minute
		if want {
			if time.Since(listenAt) > 15*time.Second {
				listenAt = time.Now()
				var in []model.Inbound
				database.GetDB().Where("enable = ?", true).Order("id").Find(&in)
				card, addrs := observerAddresses()
				listen = observerListen(in, card, addrs)
			}
			if r.Listen, r.Sensor = listen, "ready"; listen == "" {
				r.Sensor = "none"
			}
		}
		return r
	}
	return opt
}

// observerAddresses is the network card that leads outside, and its addresses.
func observerAddresses() (string, []netip.Addr) {
	for _, to := range []string{"1.1.1.1:53", "[2606:4700:4700::1111]:53"} {
		c, err := net.Dial("udp", to) // sends nothing
		if err != nil {
			continue
		}
		mine := c.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()
		c.Close()
		cards, err := net.Interfaces()
		if err != nil {
			return "", nil
		}
		for _, card := range cards {
			l, err := card.Addrs()
			if err != nil {
				continue
			}
			var out []netip.Addr
			here := false
			for _, a := range l {
				x, err := netip.ParsePrefix(a.String())
				if ip := x.Addr(); err == nil && ip.IsGlobalUnicast() && ip.Zone() == "" {
					out, here = append(out, ip), here || ip == mine
				}
			}
			if here {
				return card.Name, out
			}
		}
	}
	return "", nil
}

// observerListen names what to watch: every REALITY inbound over TCP that is
// open to the network, on the card that leads outside. Eight at most.
func observerListen(inbounds []model.Inbound, card string, addrs []netip.Addr) string {
	if card == "" {
		return ""
	}
	var out []string
	for i := range inbounds {
		in := &inbounds[i]
		var st struct{ Security, Network string }
		if json.Unmarshal([]byte(in.StreamSettings), &st) != nil || st.Security != "reality" || in.Port <= 0 || in.Port > 65535 {
			continue
		}
		switch strings.ToLower(st.Network) {
		case "", "raw", "tcp", "grpc", "xhttp", "splithttp", "h2", "http", "httpupgrade", "ws":
		default:
			continue
		}
		only, err := netip.ParseAddr(strings.Trim(in.Listen, "[] "))
		for _, a := range addrs {
			if in.Listen != "" && (err != nil || !only.IsUnspecified() && only != a || only.IsUnspecified() && only.Is4() && !a.Is4()) {
				continue
			}
			if e := netip.AddrPortFrom(a, uint16(in.Port)).String(); !slices.Contains(out, e) && len(out) < 8 {
				out = append(out, e)
			}
		}
	}
	if len(out) == 0 {
		return ""
	}
	return card + " " + strings.Join(out, ",")
}

// ---------- the page ----------

type ReachLearnMinute struct {
	At       int64 `json:"at"`
	Starts   int   `json:"starts"` // -1: not known
	Refused  int   `json:"refused"`
	Learned  bool  `json:"learned"`
	Unusual  bool  `json:"unusual"`
	Trouble  bool  `json:"trouble"`
	Complete bool  `json:"complete"`
}

// ReachLearn is what the observer and its models know, in short.
type ReachLearn struct {
	On      bool   `json:"on"`
	Sensor  string `json:"sensor"` // off, none, waiting, starting, running, stale, unavailable
	Learned int64  `json:"learned"`
	Need    int64  `json:"need"` // minutes until the short-term model speaks
	// learning, ready (but nothing to compare with yet), usual, unusual
	Short   string             `json:"short"`
	Long    string             `json:"long"`
	Boost   bool               `json:"boost"` // a model with examples was put in by hand
	Fitted  int64              `json:"fitted"`
	Waits   bool               `json:"waits"`   // something looks wrong, so it does not learn from this
	Trouble string             `json:"trouble"` // which rule noticed something, empty: none
	Minutes []ReachLearnMinute `json:"minutes"`
}

var observerRules = map[string]string{
	"many early closes": "early", "majority of observed hellos reset without reply": "reset", "large decline in prompt reply fraction": "slow",
	"sustained low-volume resets without reply": "reset", "sustained low-volume delay in replies": "slow", "repeated rejections": "refused",
}

func reachLearnView() ReachLearn {
	s := ReachObserverStatus()
	v := ReachLearn{On: reachLearns(), Sensor: s.Sensor, Learned: s.Learned, Need: 250, Short: "learning", Long: "learning", Fitted: s.Fitted * 60, Minutes: []ReachLearnMinute{}}
	for _, r := range s.Recent {
		m := ReachLearnMinute{At: r.Minute * 60, Starts: -1, Refused: -1, Complete: !r.Incomplete, Trouble: r.Service.Disruption}
		if r.Flows != nil {
			m.Starts = *r.Flows
		}
		if r.Rejections != nil {
			m.Refused = *r.Rejections
		}
		if x := r.Models; x != nil {
			m.Learned, m.Unusual = strings.HasPrefix(x.Learning, "updated"), x.HSTUnusual && x.IsolationUnusual
			if x.HST != nil {
				// what counts as unusual is known only after the first fit
				if v.Short = "ready"; s.Fitted > 0 {
					v.Short = "usual"
				}
				if x.HSTUnusual {
					v.Short = "unusual"
				}
			}
			if x.Isolation != nil {
				if v.Long = "usual"; x.IsolationUnusual {
					v.Long = "unusual"
				}
			}
			v.Boost = v.Boost || x.ImpactMargin != nil
		}
		v.Waits = m.Complete && !m.Learned
		v.Trouble = ""
		if r.Service.Disruption || r.Rule == "repeated rejections" {
			v.Trouble = observerRules[r.Rule]
		}
		v.Minutes = append(v.Minutes, m)
	}
	return v
}
