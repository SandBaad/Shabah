package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/alireza0/x-ui/logger"
)

// The exit answers checks at its own end of each tunnel, whatever way they
// come. A question and its answer are 32 bytes each and signed with a key only
// the two servers have:
//
//	'S' version command status | number (4) | nonce (8) | signature (16)
const (
	askEcho  = 'E' // are you there
	askPort  = 'T' // does something answer at your port n
	askBulk  = 'B' // send me n bytes
	askWake  = 'W' // the main server is lost: take its users, for n seconds
	askRoute = 'R' // does the route known by number n still lead to you
	askDoor  = 'D' // where do clients' connections come in, and did test note n get there

	askLen     = 32
	askMaxBulk = 4 << 20
)

var errAsk = errors.New("the other end gave no valid answer")

func askSign(key string, m []byte, answer bool) []byte {
	h := hmac.New(sha256.New, []byte(key))
	if answer {
		h.Write([]byte{1})
	}
	h.Write(m[:16])
	return h.Sum(nil)[:16]
}

func askFrame(key string, cmd, status byte, n uint32, nonce []byte, answer bool) []byte {
	m := make([]byte, askLen)
	m[0], m[1], m[2], m[3] = 'S', 1, cmd, status
	binary.BigEndian.PutUint32(m[4:], n)
	copy(m[8:16], nonce)
	copy(m[16:], askSign(key, m, answer))
	return m
}

// askExit puts one question over a connection to the exit's echo port. It returns
// the answer's number and how long it took.
func askExit(c net.Conn, key string, cmd byte, n uint32, limit time.Duration) (uint32, time.Duration, error) {
	start := time.Now()
	_ = c.SetDeadline(start.Add(limit))
	nonce := make([]byte, 8)
	_, _ = rand.Read(nonce)
	if _, err := c.Write(askFrame(key, cmd, 0, n, nonce, false)); err != nil {
		return 0, 0, err
	}
	m := make([]byte, askLen)
	if _, err := io.ReadFull(c, m); err != nil {
		return 0, 0, err
	}
	if m[0] != 'S' || m[2] != cmd || !hmac.Equal(m[8:16], nonce) || !hmac.Equal(m[16:], askSign(key, m, true)) {
		return 0, 0, errAsk
	}
	got := binary.BigEndian.Uint32(m[4:])
	if cmd == askBulk {
		if left, err := io.CopyN(io.Discard, c, int64(got)); err != nil {
			return uint32(left), time.Since(start), err
		}
	}
	return got, time.Since(start), nil
}

// echoAnswer answers at one address.
type echoAnswer struct {
	pair int
	addr string
	key  string
	stop context.CancelFunc
	done chan struct{}
}

// onWake is called when an entry asks this server to take the users over.
var onWake = func(time.Duration) bool { return false }

func startEchoAnswer(pair int, ip string, port int, key string) *echoAnswer {
	ctx, cancel := context.WithCancel(context.Background())
	s := &echoAnswer{pair: pair, addr: net.JoinHostPort(ip, strconv.Itoa(port)), key: key, stop: cancel, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		told := false
		for ctx.Err() == nil {
			ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", s.addr)
			if err != nil {
				if !told {
					logger.Warning("tunnels: checks cannot be answered at ", s.addr, ": ", err)
					told = true
				}
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second): // the tunnel may not be up yet
				}
				continue
			}
			told = false
			go func() { <-ctx.Done(); ln.Close() }()
			slots := make(chan struct{}, 64)
			for {
				c, err := ln.Accept()
				if err != nil {
					ln.Close()
					break
				}
				select {
				case slots <- struct{}{}:
					go func() { defer func() { <-slots }(); s.answer(c, ip) }()
				default:
					c.Close()
				}
			}
		}
	}()
	return s
}

func (s *echoAnswer) close() {
	s.stop()
	<-s.done
}

// answer takes one question after the other: an entry keeps a line open.
func (s *echoAnswer) answer(c net.Conn, ip string) {
	defer c.Close()
	for s.one(c, ip) {
	}
}

func (s *echoAnswer) one(c net.Conn, ip string) (more bool) {
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	m := make([]byte, askLen)
	if _, err := io.ReadFull(c, m); err != nil {
		return false
	}
	if m[0] != 'S' || !hmac.Equal(m[16:], askSign(s.key, m, false)) {
		return false
	}
	n := binary.BigEndian.Uint32(m[4:])
	reply := func(n uint32) {
		_, err := c.Write(askFrame(s.key, m[2], 0, n, m[8:16], true))
		more = err == nil
	}
	switch m[2] {
	case askEcho:
		reply(n)
	case askPort:
		if answersAt(net.JoinHostPort(ip, strconv.Itoa(int(n)))) {
			reply(1)
		} else {
			reply(0)
		}
	case askWake:
		if onWake(time.Duration(min(n, 3600)) * time.Second) {
			reply(1)
		} else {
			reply(0)
		}
	case askRoute:
		yes, sure := routeAnswer(s.pair, n)
		if !sure {
			return // no word is better than a wrong one
		}
		if yes {
			reply(1)
		} else {
			reply(0)
		}
	case askDoor:
		reply(doors.ask(ip, uint16(n)))
	case askBulk:
		n = min(n, askMaxBulk)
		reply(n)
		b := make([]byte, 16<<10)
		_, _ = rand.Read(b)
		for n > 0 {
			k := min(n, uint32(len(b)))
			if _, err := c.Write(b[:k]); err != nil {
				return false
			}
			n -= k
		}
	}
	return more
}

func answersAt(addr string) bool {
	c, err := net.DialTimeout("tcp4", addr, 2*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// echoSet are the ones this server runs, by pair.
type echoSet struct {
	mu  sync.Mutex
	run map[int]*echoAnswer
}

func (e *echoSet) apply(cs []CarrySpec) {
	e.mu.Lock()
	defer e.mu.Unlock()
	want := map[int]CarrySpec{}
	for _, c := range cs {
		if c.Side == "exit" && c.Echo > 0 && c.Key != "" {
			want[c.Pair] = c
		}
	}
	for pair, s := range e.run {
		if c, ok := want[pair]; !ok || s.addr != net.JoinHostPort(c.Exit, strconv.Itoa(c.Echo)) || s.key != c.Key {
			s.close()
			delete(e.run, pair)
		}
	}
	if e.run == nil {
		e.run = map[int]*echoAnswer{}
	}
	for pair, c := range want {
		if e.run[pair] == nil {
			e.run[pair] = startEchoAnswer(pair, c.Exit, c.Echo, c.Key)
		}
	}
}
