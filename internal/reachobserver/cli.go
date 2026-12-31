package reachobserver

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const maxFlows = 32768

type Window struct {
	Version int
	Minute  int64
	Flows   []Flow
	Events  []Event
	Health  Health
}
type Tap struct {
	Reason uint8
	Peer   string
	At     int64
	Drops  uint64
	ID     uint64
}
type update struct {
	wire.Message
	Event    *Event
	State    string
	Upstream uint64
}

var drops, readerDrops atomic.Int64

func offer(c chan update, u update) {
	select {
	case c <- u:
	default:
		if u.State != "" || u.Event != nil {
			readerDrops.Add(1)
		} else {
			drops.Add(1)
		}
	}
}
func socket(path string, c chan update, tap bool) error {
	a := &net.UnixAddr{Name: path, Net: "unixgram"}
	l, err := net.ListenUnixgram("unixgram", a)
	if err != nil {
		return err
	}
	if err = os.Chmod(path, 0660); err != nil {
		return err
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, _, err := l.ReadFromUnix(buf)
			if err != nil {
				return
			}
			var u update
			if tap {
				var t Tap
				if json.Unmarshal(buf[:n], &t) != nil {
					readerDrops.Add(1)
					continue
				}
				u.Upstream = t.Drops
				if t.Peer == "" {
					u.State = "reader"
				} else {
					p, err := netip.ParseAddrPort(t.Peer)
					if err != nil || p.Port() == 0 {
						readerDrops.Add(1)
						continue
					}
					u.Event = &Event{Kind: "rejection", At: t.At, Peer: p.String(), Ingest: time.Now().UnixMilli(), Uncertainty: 500, ID: t.ID, Reason: t.Reason}
				}
			} else if json.Unmarshal(buf[:n], &u.Message) != nil || u.Flow == nil && u.Health == nil {
				drops.Add(1)
				continue
			}
			offer(c, u)
		}
	}()
	return nil
}

// Read only newly appended lines. Never hold a rotated file open between polls.
func tail(path string, c chan update, fromStart bool, omit map[string]bool) {
	var old os.FileInfo
	var off int64
	var pending []byte
	var discard bool
	for ; ; time.Sleep(200 * time.Millisecond) {
		f, err := os.Open(path)
		if err != nil {
			offer(c, update{State: "down"})
			continue
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			f.Close()
			offer(c, update{State: "down"})
			continue
		}
		if old == nil {
			if !fromStart {
				off = info.Size()
			}
		} else if !os.SameFile(info, old) || info.Size() < off {
			off = 0
			pending = nil
			discard = false
			offer(c, update{State: "restart"})
		}
		old = info
		buf := make([]byte, 65536)
		n, err := f.ReadAt(buf, off)
		f.Close()
		if err != nil && err != io.EOF {
			offer(c, update{State: "down"})
			continue
		}
		off += int64(n)
		offer(c, update{State: "reader"})
		for _, b := range buf[:n] {
			if b != '\n' {
				if len(pending) < 8192 {
					pending = append(pending, b)
				} else {
					discard = true
				}
				continue
			}
			if discard {
				offer(c, update{State: "bad"})
			} else if e, ok := xray(string(pending), time.Now().UnixMilli()); ok {
				if !omit[e.Peer] {
					offer(c, update{Event: &e})
				}
			} else if bytes.Contains(pending, []byte("REALITY: processed invalid")) {
				offer(c, update{State: "bad"})
			} else if bytes.Contains(pending, []byte("Xray ")) && bytes.Contains(pending, []byte(" started")) {
				offer(c, update{State: "restart"})
			}
			clear(pending)
			pending = pending[:0]
			discard = false
		}
	}
}

type flowID struct {
	peer, local string
	start       int64
}
type buffer struct {
	fs                 []Flow
	es                 []Event
	seen               map[flowID]bool
	ids                map[Event]bool
	h                  Health
	lastP, lastX, boot int64
	file               bool
	lastVerified       int64
}

func valid(f Flow) bool {
	p, e := netip.ParseAddrPort(f.Peer)
	a, l := netip.ParseAddrPort(f.Listener)
	return e == nil && l == nil && p.Port() > 0 && a.Port() > 0 && f.Start <= f.End && f.End-f.Start <= 32000 && (f.Hello == "complete" || f.Hello == "partial" || f.Hello == "absent" || f.Hello == "unknown")
}
func (b *buffer) add(u update, now int64) {
	switch u.State {
	case "reader":
		b.lastX = now
	case "down":
		if b.lastX != 0 {
			b.h.Invalid++
			b.h.ReaderFaults++
		}
		b.lastX = 0
		b.lastVerified = 0
	case "restart":
		b.lastVerified = 0
		b.h.Restarts++
		b.h.ReaderFaults++
	case "bad":
		b.h.Invalid++
		b.h.ReaderFaults++
	}
	if u.Upstream > 0 {
		b.h.UpstreamDrops = int64(u.Upstream)
	}
	if u.Health != nil {
		if b.boot != 0 && u.Boot != b.boot {
			b.h.Restarts++
		}
		b.boot = u.Boot
		b.h.Capture = *u.Health
		b.lastP = now
	}
	if u.Flow != nil {
		f := *u.Flow
		if !valid(f) {
			b.h.Invalid++
			return
		}
		if f.Start < now-35000 || f.End > now+2000 {
			b.h.Late++
			return
		}
		if len(b.fs) >= maxFlows {
			b.h.QueueDrops++
			return
		}
		if b.seen == nil {
			b.seen = map[flowID]bool{}
		}
		id := flowID{f.Peer, f.Listener, f.Start}
		if b.seen[id] {
			b.h.Duplicate++
			return
		}
		b.seen[id] = true
		b.fs = append(b.fs, f)
		b.lastP = now
	}
	if u.Event != nil {
		e := *u.Event
		if e.Kind != "rejection" && e.Kind != "verified_accept" && e.Kind != "fetch" {
			b.h.Invalid++
			b.h.ReaderFaults++
			return
		}
		if e.Peer != "" {
			p, err := netip.ParseAddrPort(e.Peer)
			if err != nil || p.Port() == 0 {
				e.Peer = ""
			}
		}
		if e.Self {
			return
		}
		if e.At < now-35000 || e.At > now+2000 {
			b.h.Late++
			b.h.ReaderFaults++
			return
		}
		key := e
		key.Ingest = 0
		if b.ids == nil {
			b.ids = map[Event]bool{}
		}
		if b.ids[key] {
			b.h.Duplicate++
			return
		}
		if len(b.es) >= 16384 {
			b.h.QueueDrops++
			b.h.ReaderFaults++
			return
		}
		b.lastVerified = now
		b.ids[key] = true
		b.es = append(b.es, e)
		b.lastX = now
	}
}
func (b *buffer) health(now int64) Health {
	return b.withLoss(now, drops.Load(), readerDrops.Load())
}
func (b *buffer) withLoss(now, packetLost, readerLost int64) Health {
	h := b.h
	h.QueueDrops += packetLost + readerLost
	h.ReaderFaults += readerLost
	h.Packet = b.lastP > 0 && now-b.lastP <= 4000
	h.Xray = b.lastX > 0 && now-b.lastX <= 4000
	h.Exporter = h.Xray && !b.file
	h.FileReader = h.Xray && b.file
	h.Core = "unknown"
	h.RecentDelivery = h.Xray && b.lastVerified > 0 && now >= b.lastVerified && now-b.lastVerified <= 90000
	h.Unconfirmed = !h.RecentDelivery
	h.ReaderStale = b.lastX > 0 && !h.Xray
	h.Stale = b.lastP > 0 && !h.Packet || h.ReaderStale
	return h
}
func (b *buffer) trim(cut int64) {
	fs := b.fs[:0]
	for _, f := range b.fs {
		if f.End >= cut {
			fs = append(fs, f)
		} else {
			delete(b.seen, flowID{f.Peer, f.Listener, f.Start})
		}
	}
	clear(b.fs[len(fs):])
	b.fs = fs
	es := b.es[:0]
	for _, e := range b.es {
		if e.At >= cut {
			es = append(es, e)
		} else {
			e.Ingest = 0
			delete(b.ids, e)
		}
	}
	clear(b.es[len(es):])
	b.es = es
}

type View struct {
	RemoteDrops, TLSBytes int64
	Version               int
	Visibility            string
	Health                Health
	Recent                []Report
}

func save(path string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".new-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	if err := f.Close(); e == nil {
		e = err
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}
func stream(r io.Reader, fn func([]byte) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 4096), 8<<20)
	for sc.Scan() {
		if e := fn(sc.Bytes()); e != nil {
			return e
		}
	}
	return sc.Err()
}
func require(ok bool) {
	if !ok {
		fmt.Fprintln(os.Stderr, "operation unavailable: check command, input format, permissions and local paths")
		os.Exit(2)
	}
}

// Main is the standalone debugging CLI. The panel never calls it.
func Main() {
	syscall.Umask(0077)
	require(len(os.Args) > 1)
	cmd := os.Args[1]
	flags := flag.NewFlagSet(cmd, flag.ExitOnError)
	dir := flags.String("dir", "work", "private state directory")
	log := flags.String("log", "", "local UTC Xray stream file")
	omit := flags.String("exclude", "", "self-check endpoints")
	start := flags.Bool("from-start", false, "read fresh lab file from start")
	text := flags.Bool("text", false, "human readable output")
	model := flags.String("model", "", "trusted field model")
	remote := flags.String("remote", "", "private analyzer IP:port")
	remoteVersion := flags.Int("remote-version", 2, "aggregate version (1 for legacy analyzer, 2 for packet coverage and disruption)")
	certs := flags.String("certs", "", "dedicated credentials directory")
	history := flags.Bool("history", false, "retain up to 14 UTC days of local count candidates")
	hold := flags.Bool("hold", false, "freeze learning for maintenance or confirmed incident")
	flags.Parse(os.Args[2:])
	path := filepath.Join(*dir, "status.json")
	printReport := func(r Report) {
		if *text {
			fmt.Println(r.text())
		} else {
			json.NewEncoder(os.Stdout).Encode(r)
		}
	}
	switch cmd {
	case "analyze":
		serve(*remote, *certs)
	case "send-lab":
		sendOnce(*remote, *certs)
	case "lab-score":
		labScore(*dir)
	case "bench":
		bench(*dir, *start)
	case "status", "health", "incidents":
		var v View
		data, err := os.ReadFile(path)
		require(err == nil && json.Unmarshal(data, &v) == nil)
		info, _ := os.Stat(path)
		if info == nil || time.Since(info.ModTime()) > 5*time.Second {
			v.Visibility = "stale"
			v.Health.Stale = true
			v.Health.Unconfirmed = true
			v.Health.RecentDelivery = false
			v.Health.Packet = false
			v.Health.Xray = false
			v.Health.Exporter = false
			v.Health.FileReader = false
		}
		if cmd == "incidents" {
			for _, r := range v.Recent {
				printReport(r)
			}
		} else if *text {
			fmt.Printf("%s | packets %t, Xray reader %t, stale %t, unconfirmed delivery %t, kernel loss %d, queue drops %d, late %d, restarts %d\n", v.Visibility, v.Health.Packet, v.Health.Xray, v.Health.Stale, v.Health.Unconfirmed, v.Health.Capture.Loss, v.Health.QueueDrops, v.Health.Late, v.Health.Restarts)
		} else {
			if cmd == "health" {
				v.Recent = nil
			}
			json.NewEncoder(os.Stdout).Encode(v)
		}
	case "replay":
		wkr := openWorker("", *model)
		require(stream(os.Stdin, func(line []byte) error {
			var w Window
			if json.Unmarshal(line, &w) != nil || w.Version < 0 || w.Version > 1 || w.Minute < 0 || w.Minute > 1000000000 || len(w.Events) > 16384 || len(w.Flows) > maxFlows {
				return errors.New("invalid")
			}
			b := buffer{h: w.Health}
			for _, f := range w.Flows {
				b.add(update{Message: wire.Message{Flow: &f}}, f.End)
			}
			for _, e := range w.Events {
				b.add(update{Event: &e}, e.Ingest)
			}
			r, _ := summarize(w.Minute, b.fs, b.es, b.h)
			wkr.apply(&r, impaired(b.h, Health{}))
			printReport(r)
			return nil
		}) == nil)
	case "local":
		require(os.MkdirAll(*dir, 0700) == nil)
		st, err := os.Stat(*dir)
		require(err == nil && st.Mode().Perm()&0022 == 0)
		guard, err := os.Open(*dir)
		require(err == nil)
		defer guard.Close()
		require(syscall.Flock(int(guard.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil)
		inbox := make(chan update, 512)
		for _, name := range []string{"packet", "tap"} {

			p := filepath.Join(*dir, name+".sock")
			if info, err := os.Lstat(p); err == nil {
				require(info.Mode()&os.ModeSocket != 0 && os.Remove(p) == nil)
			}
			if name == "tap" && *log != "" {
				continue
			}
			require(socket(p, inbox, name == "tap") == nil)
			defer os.Remove(p)
		}
		exclude := map[string]bool{}
		for _, p := range strings.Split(*omit, ",") {
			exclude[p] = true
		}
		if *log != "" {
			go tail(*log, inbox, *start, exclude)
		}
		wkr := openWorker(filepath.Join(*dir, "baseline.json"), *model)
		link := connect(*remote, *certs, *remoteVersion)
		clock := windows{w: wkr}
		var b buffer
		b.file = *log != ""
		b.h.Maintenance = *hold
		v := View{Version: 1, Recent: []Report{}}
		clock.reset(time.Now())
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		tick := time.NewTicker(time.Second)
		for {
			select {
			case <-sig:
				return
			case u := <-inbox:
				b.add(u, time.Now().UnixMilli())
			case t := <-tick.C:
				v.Health = b.health(t.UnixMilli())
				v.Visibility = v.Health.state()
				if ready := clock.tick(t, &b, v.Health); ready != nil {
					r := *ready
					if *history && r.ModelEligible && r.Models.Learning == "updated" && appendCandidate(*dir, r) != nil {
						r.Models.Learning += "; history unavailable"
					}
					link.submit(&r)

					v.push(r)
					printReport(r)
				}
				link.refresh(&v)
				if save(path, v) != nil {
					b.h.Invalid++
				}
			}
		}
	default:
		require(false)
	}
}
