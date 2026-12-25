package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/logger"
)

// Every network tells the rest of the internet which addresses are found
// there. RIPE, which hands out addresses in Europe and the Middle East, listens
// to hundreds of large routers and answers anybody who asks what they know.
//
// Before two of the last nationwide cuts the signs to Iran's IPv6 addresses
// were taken down hours or days ahead, while IPv4 looked normal. So a few large
// address blocks of the big operators are asked for in turn.
var iranNetworks = []string{"197207", "44244", "58224", "31549", "57218", "43754", "49666", "48159"}

const (
	routesList   = 24 * time.Hour  // how often the blocks to ask for are chosen anew
	routesStep   = 4 * time.Minute // one block of each family
	routesFull   = 30 * time.Minute
	routesOld    = 3 * 24 * time.Hour // longer than this is how things are, not a sign
	routesPerFam = 12
)

type routeBlock struct {
	Prefix string `json:"prefix"`
	ASN    string `json:"asn"`
	Seen   int    `json:"seen"`  // routers that know the way
	Usual  int    `json:"usual"` // the most that did
	At     int64  `json:"at"`    // last asked, 0 never
	Gone   int64  `json:"gone"`  // since when hardly any knows it
}

type routeWatch struct {
	mu       sync.Mutex
	blocks   [2][]*routeBlock // IPv4, IPv6
	next     [2]int
	listed   time.Time
	tried    time.Time
	full     time.Time
	answered time.Time
	base     string
	client   *http.Client
}

var worldRoutes = &routeWatch{base: "https://stat.ripe.net/data/", client: &http.Client{Timeout: 40 * time.Second}}

func (w *routeWatch) ask(ctx context.Context, call, resource string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.base+call+"/data.json?sourceapp=shabah-panel&resource="+resource, nil)
	if err != nil {
		return err
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("RIPEstat answered %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

// choose picks the largest blocks of the big operators. One that was there for
// most of the last two weeks but is gone now is picked as well: a panel started
// after the signs were taken down must notice too.
func (w *routeWatch) choose(ctx context.Context) error {
	type pick struct {
		p    netip.Prefix
		asn  string
		gone int64
	}
	var fam [2][][]pick
	for _, asn := range iranNetworks {
		var got struct {
			Data struct {
				Prefixes []struct {
					Prefix    string
					Timelines []struct{ Starttime, Endtime string }
				}
			}
		}
		if err := w.ask(ctx, "announced-prefixes", "AS"+asn, &got); err != nil {
			return err
		}
		const form = "2006-01-02T15:04:05"
		var newest time.Time
		for _, p := range got.Data.Prefixes {
			for _, t := range p.Timelines {
				if e, err := time.Parse(form, t.Endtime); err == nil && e.After(newest) {
					newest = e
				}
			}
		}
		var l [2][]pick
		for _, p := range got.Data.Prefixes {
			pfx, err := netip.ParsePrefix(p.Prefix)
			if err != nil {
				continue
			}
			var total time.Duration
			var end time.Time
			for _, t := range p.Timelines {
				a, err1 := time.Parse(form, t.Starttime)
				b, err2 := time.Parse(form, t.Endtime)
				if err1 == nil && err2 == nil {
					total += b.Sub(a)
					if b.After(end) {
						end = b
					}
				}
			}
			if total < 5*24*time.Hour {
				continue
			}
			x := pick{p: pfx, asn: asn}
			if end.Before(newest) {
				x.gone = end.Unix()
			}
			f := 0
			if pfx.Addr().Is6() {
				f = 1
			}
			l[f] = append(l[f], x)
		}
		for f := range l {
			slices.SortFunc(l[f], func(a, b pick) int {
				if a.p.Bits() != b.p.Bits() {
					return a.p.Bits() - b.p.Bits()
				}
				return a.p.Addr().Compare(b.p.Addr())
			})
			fam[f] = append(fam[f], l[f])
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for f := range fam {
		had := map[string]*routeBlock{}
		for _, b := range w.blocks[f] {
			had[b.Prefix] = b
		}
		var out []*routeBlock
		for i := 0; len(out) < routesPerFam; i++ { // one of each operator in turn
			more := false
			for _, l := range fam[f] {
				if i < len(l) && len(out) < routesPerFam {
					more = true
					b := had[l[i].p.String()]
					if b == nil {
						b = &routeBlock{Prefix: l[i].p.String(), ASN: l[i].asn, Gone: l[i].gone}
					}
					out = append(out, b)
				}
			}
			if !more {
				break
			}
		}
		// what is gone now must not be forgotten because the list no longer has it
		for _, b := range w.blocks[f] {
			if b.Gone > 0 && time.Since(time.Unix(b.Gone, 0)) < routesOld && !slices.Contains(out, b) {
				out = append(out, b)
			}
		}
		w.blocks[f] = out
	}
	w.listed = time.Now()
	return nil
}

// look counts the routers that know the way to a block right now.
func (w *routeWatch) look(ctx context.Context, b *routeBlock, now time.Time) error {
	var got struct {
		Status string
		Data   struct {
			RRCs *[]struct {
				Peers []struct {
					Prefix string `json:"prefix"`
				} `json:"peers"`
			} `json:"rrcs"`
			Latest string `json:"latest_time"`
		}
	}
	if err := w.ask(ctx, "looking-glass", b.Prefix, &got); err != nil {
		return err
	}
	if got.Status != "ok" || got.Data.RRCs == nil {
		return fmt.Errorf("RIPEstat has no answer now")
	}
	// an answer from long ago says nothing about now
	if at, err := time.Parse("2006-01-02T15:04:05", got.Data.Latest); err == nil && now.Sub(at) > time.Hour {
		return fmt.Errorf("RIPEstat's data is old: %s", got.Data.Latest)
	}
	n := 0
	for _, r := range *got.Data.RRCs {
		n += len(r.Peers)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	b.Seen, b.At = n, now.Unix()
	b.Usual = max(b.Usual, n)
	usual := max(b.Usual, 40)
	switch {
	case n*4 >= usual:
		b.Gone = 0
	case b.Gone == 0:
		b.Gone = now.Unix()
	}
	w.answered = now
	return nil
}

// step asks for the next blocks; as soon as one is missing, for all of them.
func (w *routeWatch) step(ctx context.Context, now time.Time) {
	if now.Sub(w.tried) < routesStep {
		return
	}
	w.tried = now
	if now.Sub(w.listed) > routesList {
		if err := w.choose(ctx); err != nil {
			logger.Debug("reach, routes: ", err)
			if len(w.blocks[0])+len(w.blocks[1]) == 0 {
				return
			}
		}
	}
	missing := false
	for f := range w.blocks {
		if len(w.blocks[f]) == 0 {
			continue
		}
		b := w.blocks[f][w.next[f]%len(w.blocks[f])]
		w.next[f]++
		was := b.Gone
		if err := w.look(ctx, b, now); err != nil {
			logger.Debug("reach, routes: ", err)
			return
		}
		missing = missing || b.Gone > 0 && was == 0 || was > 0 && b.Gone == 0
	}
	if first := w.full.IsZero(); !first && !missing && (!w.anyGone() || now.Sub(w.full) < routesFull) {
		return
	}
	w.full = now
	for f := range w.blocks {
		for _, b := range w.blocks[f] {
			if b.At == now.Unix() {
				continue
			}
			if err := w.look(ctx, b, now); err != nil {
				logger.Debug("reach, routes: ", err)
				return
			}
		}
	}
}

func (w *routeWatch) anyGone() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, l := range w.blocks {
		for _, b := range l {
			if b.Gone > 0 {
				return true
			}
		}
	}
	return false
}

// state returns copies for the page and the verdict.
func (w *routeWatch) state() (blocks [2][]routeBlock, answered time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for f, l := range w.blocks {
		blocks[f] = []routeBlock{}
		for _, b := range l {
			blocks[f] = append(blocks[f], *b)
		}
	}
	return blocks, w.answered
}

// judgeRoutes: IPv6 disappearing is the early sign; IPv4 disappearing is the
// cut itself, and fewer missing blocks are enough.
func judgeRoutes(blocks [2][]routeBlock, now time.Time) []Finding {
	var out []Finding
	for f, need := range []int{4, 2} { // of every ten... of every four
		all, gone, since := 0, 0, int64(0)
		for _, b := range blocks[f] {
			if b.At == 0 {
				continue
			}
			all++
			if b.Gone > 0 {
				gone++
				if since == 0 || b.Gone < since {
					since = b.Gone
				}
			}
		}
		if all < 3 || gone == 0 || gone*need < all {
			continue
		}
		x := Finding{Sense: "routes", Level: LevelAlarm, Code: []string{"v4Gone", "v6Gone"}[f], Args: map[string]string{"n": fmt.Sprint(gone), "m": fmt.Sprint(all)}, Since: since}
		if now.Sub(time.Unix(since, 0)) > routesOld {
			x.Level, x.Code = LevelHint, x.Code+"Old"
		}
		out = append(out, x)
	}
	return out
}

func blockFamily(p string) string {
	if strings.Contains(p, ":") {
		return "IPv6"
	}
	return "IPv4"
}
