package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/alireza0/x-ui/logger"

	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// The name is moved by hand or through Cloudflare. The token comes with the
// request, is used and forgotten: it is never saved or logged.
// ---------------------------------------------------------------------------

// DNSChange is a record as it was and as it is now.
type DNSChange struct {
	Name    string `json:"name"`
	From    string `json:"from"`
	To      string `json:"to"`
	Proxied bool   `json:"proxied"`
	TTL     int    `json:"ttl"` // 1: automatic
	At      int64  `json:"at,omitempty"`
}

var (
	ErrDNSToken   = errors.New("dnsToken")   // refused
	ErrDNSZone    = errors.New("dnsZone")    // the token sees no zone for the name
	ErrDNSRecord  = errors.New("dnsRecord")  // not exactly one address
	ErrDNSAlias   = errors.New("dnsAlias")   // it only points to another name
	ErrDNSSix     = errors.New("dnsSix")     // an IPv6 address would stay behind
	ErrDNSChanged = errors.New("dnsChanged") // somebody else changed it
	ErrDNSDown    = errors.New("dnsDown")
)

var cloudflareAPI = "https://api.cloudflare.com/client/v4"

type cloudflare struct{ token string }

func (c cloudflare) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, cloudflareAPI+path, body)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(r)
	if err != nil {
		return ErrDNSDown
	}
	defer resp.Body.Close()
	var v struct {
		Success bool            `json:"success"`
		Result  json.RawMessage `json:"result"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&v)
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusBadRequest && len(v.Errors) > 0 && v.Errors[0].Code == 6003:
		return ErrDNSToken
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || err != nil:
		return ErrDNSDown
	case !v.Success:
		if len(v.Errors) > 0 {
			return fmt.Errorf("Cloudflare: %s", truncateRunes(v.Errors[0].Message, 200))
		}
		return ErrDNSDown
	}
	return json.Unmarshal(v.Result, out)
}

type cfRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	TTL     int    `json:"ttl"`
}

// record finds the one address of a name.
func (c cloudflare) record(ctx context.Context, name string) (zone string, r cfRecord, err error) {
	for z := name; strings.Contains(z, "."); _, z, _ = strings.Cut(z, ".") {
		var zones []struct {
			ID string `json:"id"`
		}
		if err = c.call(ctx, http.MethodGet, "/zones?name="+url.QueryEscape(z), nil, &zones); err != nil {
			return "", r, err
		}
		if len(zones) == 1 {
			zone = zones[0].ID
			break
		}
	}
	if zone == "" {
		return "", r, ErrDNSZone
	}
	var all, four []cfRecord
	if err = c.call(ctx, http.MethodGet, "/zones/"+zone+"/dns_records?per_page=100&name="+url.QueryEscape(name), nil, &all); err != nil {
		return "", r, err
	}
	for _, x := range all {
		switch x.Type {
		case "CNAME":
			return "", r, ErrDNSAlias
		case "AAAA":
			return "", r, ErrDNSSix
		case "A":
			four = append(four, x)
		}
	}
	if len(four) != 1 {
		return "", r, ErrDNSRecord
	}
	return zone, four[0], nil
}

// serveTarget is where the name has to lead in this step.
func serveTarget(st Serve) (string, error) {
	if st.Step == serveBack {
		return mainAddress(), nil
	}
	m := mirrorNode()
	if m == nil {
		return "", ErrServeNoBackup
	}
	return nodeEndpoint(m), nil
}

// MoveName shows the record as it is and as it would be, or changes it. from is
// what the owner saw: if it is another by now, nothing is changed.
func (s *ClusterService) MoveName(ctx context.Context, token, from string, apply bool) (ch DNSChange, err error) {
	serveMu.Lock()
	defer serveMu.Unlock()
	st := loadServe()
	if st.Step == "" {
		return ch, ErrServeStep
	}
	to, err := serveTarget(st)
	if err != nil {
		return ch, err
	}
	if token = strings.TrimSpace(token); token == "" {
		return ch, ErrDNSToken
	}
	c := cloudflare{token}
	zone, r, err := c.record(ctx, st.Name)
	if err != nil {
		return ch, err
	}
	ch = DNSChange{Name: st.Name, From: r.Content, To: to, Proxied: r.Proxied, TTL: r.TTL}
	if !apply {
		return ch, nil
	}
	if r.Content != from {
		return ch, ErrDNSChanged
	}
	if r.Content != to {
		// only the address: how long it is kept and whether Cloudflare stands in front stay
		var now cfRecord
		if err := c.call(ctx, http.MethodPatch, "/zones/"+zone+"/dns_records/"+r.ID, map[string]any{"content": to}, &now); err != nil {
			return ch, err
		}
		if now.Content != to {
			return ch, ErrDNSChanged
		}
		logger.Infof("the name of the subscription leads to %s now, before it was %s", to, r.Content)
	}
	ch.At = time.Now().Unix()
	st.DNS = &ch
	return ch, writeTx(func(tx *gorm.DB) error { return st.save(tx) })
}
