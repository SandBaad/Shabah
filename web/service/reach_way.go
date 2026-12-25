package service

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A server inside Iran asks a few public addresses abroad every minute whether
// they still answer, and a few at home, to tell a cut from trouble of its own.
// None of the admin's servers are among them.
type WayTarget struct {
	Name   string `json:"name"`
	Home   bool   `json:"home,omitempty"` // inside the country
	Up     bool   `json:"up"`
	Froze  bool   `json:"froze,omitempty"`  // opens, but a longer answer stops on the way
	Worked int64  `json:"worked,omitempty"` // last time it did, before it stopped
	Whole  int64  `json:"whole,omitempty"`  // last time a longer answer came complete
	Since  int64  `json:"since,omitempty"`  // when the present state began
}

type wayAddress struct {
	name, host, port string
	home             bool
	file             string // a public test file, for the longer answer
}

var wayList = []wayAddress{
	{name: "Cloudflare", host: "1.1.1.1", port: "443"},
	{name: "Google", host: "8.8.8.8", port: "443"},
	{name: "Quad9", host: "9.9.9.9", port: "443"},
	{name: "Microsoft", host: "www.microsoft.com", port: "443"},
	{name: "Hetzner, Germany", host: "fsn1-speed.hetzner.com", port: "443", file: "/100MB.bin"},
	{name: "Hetzner, Nuremberg", host: "nbg1-speed.hetzner.com", port: "443", file: "/100MB.bin"},
	{name: "OVH, France", host: "proof.ovh.net", port: "443", file: "/files/1Mb.dat"},
	{name: "Digikala", host: "www.digikala.com", port: "443", home: true},
	{name: "Aparat", host: "www.aparat.com", port: "443", home: true},
}

const (
	wayStep  = time.Minute
	wayLong  = 10 * time.Minute // how often the longer answer is tried
	waySize  = 60 << 10
	wayFails = 3 // in a row, before a state changes
)

type wayWatch struct {
	mu     sync.Mutex
	items  map[string]*wayItem
	last   time.Time
	long   time.Time
	list   []wayAddress
	dial   func(ctx context.Context, a wayAddress) error
	fetch  func(ctx context.Context, a wayAddress) (froze, ok bool)
	active bool
}

type wayItem struct {
	t     WayTarget
	known bool
	fails int
	stuck int
}

var wayOut = &wayWatch{items: map[string]*wayItem{}, list: wayList, dial: wayDial, fetch: wayFetch}

func wayDial(ctx context.Context, a wayAddress) error {
	d := net.Dialer{Timeout: 6 * time.Second}
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(a.host, a.port))
	if err != nil {
		return err
	}
	defer c.Close()
	if net.ParseIP(a.host) != nil {
		return nil // the road itself is what counts here
	}
	t := tls.Client(c, &tls.Config{ServerName: a.host})
	_ = c.SetDeadline(time.Now().Add(8 * time.Second))
	return t.HandshakeContext(ctx)
}

// wayFetch asks for a small part of a test file. froze: it began and stopped.
func wayFetch(ctx context.Context, a wayAddress) (froze, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+a.host+a.file, nil)
	if err != nil {
		return false, false
	}
	req.Header.Set("Range", "bytes=0-"+strconv.Itoa(waySize-1))
	tr := &http.Transport{TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	began := false
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		// the handshake went through and then nothing came
		return ctx.Err() != nil && !strings.Contains(err.Error(), "handshake") && !strings.Contains(err.Error(), "dial"), false
	}
	defer resp.Body.Close()
	began = resp.StatusCode/100 == 2
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, waySize))
	return began && err != nil && n < waySize, began && n > 0 && err == nil
}

func (w *wayWatch) step(ctx context.Context, now time.Time) {
	if now.Sub(w.last) < wayStep-5*time.Second {
		return
	}
	w.last = now
	long := now.Sub(w.long) >= wayLong
	if long {
		w.long = now
	}
	var wg sync.WaitGroup
	for _, a := range w.list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			up := w.dial(ctx, a) == nil
			froze, ok := false, false
			if up && long && a.file != "" {
				froze, ok = w.fetch(ctx, a)
			}
			w.learn(a, up, froze, ok, now)
		}()
	}
	wg.Wait()
	w.mu.Lock()
	w.active = true
	w.mu.Unlock()
}

func (w *wayWatch) learn(a wayAddress, up, froze, ok bool, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	x := w.items[a.name]
	if x == nil {
		x = &wayItem{t: WayTarget{Name: a.name, Home: a.home, Since: now.Unix()}}
		w.items[a.name] = x
	}
	switch {
	case up:
		if !x.t.Up {
			x.t.Up, x.t.Since = true, now.Unix()
		}
		x.fails, x.known = 0, true
		x.t.Worked = now.Unix()
	case x.fails+1 >= wayFails:
		x.fails, x.known = wayFails, true
		if x.t.Up {
			x.t.Up, x.t.Since = false, now.Unix()
		}
	default:
		x.fails++
	}
	if ok {
		x.stuck, x.t.Froze, x.t.Whole = 0, false, now.Unix()
	} else if froze {
		if x.stuck++; x.stuck >= 2 && !x.t.Froze {
			x.t.Froze, x.t.Since = true, now.Unix()
		}
	}
}

func (w *wayWatch) state() []WayTarget {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.active {
		return nil
	}
	out := []WayTarget{}
	for _, a := range w.list {
		if x := w.items[a.name]; x != nil && x.known {
			out = append(out, x.t)
		}
	}
	return out
}

func (w *wayWatch) stop() {
	w.mu.Lock()
	w.active, w.items, w.last, w.long = false, map[string]*wayItem{}, time.Time{}, time.Time{}
	w.mu.Unlock()
}

// judgeWay judges what one server inside reports. An address that never worked
// from there is filtered anyway and says nothing new.
func judgeWay(name string, l []WayTarget, now time.Time) []Finding {
	home, homeUp, away, down, files, froze, never := 0, 0, 0, 0, 0, 0, 0
	since := int64(0)
	for _, t := range l {
		if t.Home {
			if t.Worked == 0 {
				continue // never answered, so its silence says nothing
			}
			home++
			if t.Up {
				homeUp++
			}
			continue
		}
		if t.Worked == 0 || !t.Up && now.Sub(time.Unix(t.Worked, 0)) > routesOld {
			never++
			continue
		}
		away++
		if !t.Up {
			down++
			since = max(since, t.Since)
		}
		if strings.HasPrefix(t.Name, "Hetzner") || strings.HasPrefix(t.Name, "OVH") {
			files++
			if t.Froze && t.Whole > 0 && now.Sub(time.Unix(t.Whole, 0)) < routesOld {
				froze++
				since = max(since, t.Since)
			}
		}
	}
	args := map[string]string{"server": name}
	f := func(level int, code string, n, m int) []Finding {
		args["n"], args["m"] = strconv.Itoa(n), strconv.Itoa(m)
		return []Finding{{Sense: "way", Level: level, Code: code, Args: args, Since: since}}
	}
	switch {
	case away == 0 && never > 0:
		since = 0
		return f(LevelHint, "wayNever", never, never)
	case down > 0 && down == away && home > 0 && homeUp == 0:
		return f(LevelHint, "wayOwn", down, away)
	case down >= 2 && down*2 >= away:
		return f(LevelAlarm, "wayCut", down, away)
	case froze >= 2:
		return f(LevelAlarm, "wayFroze", froze, files)
	case down > 0:
		return f(LevelHint, "waySome", down, away)
	case froze > 0:
		return f(LevelHint, "wayFrozeOne", froze, files)
	}
	return nil
}
