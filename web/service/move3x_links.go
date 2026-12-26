package service

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Comparing the links two panels give out for the same person.

const (
	ownAddress     = "localhost"
	paddingDefault = "100-1000" // the core's own
)

// linkFace is a share link taken apart by name, without what may differ from
// one fetch to the next or only names it: the title, one of several short ids,
// the spider path and hints newer apps work out themselves.
func linkFace(l string) map[string]string {
	l = strings.TrimSpace(l)
	out := map[string]string{}
	if rest, ok := strings.CutPrefix(l, "vmess://"); ok {
		b, err := base64.StdEncoding.DecodeString(rest)
		var m map[string]any
		if err != nil || json.Unmarshal(b, &m) != nil {
			return map[string]string{"form": l}
		}
		for k, v := range m {
			switch k {
			case "ps", "v":
				continue
			case "add":
				k = "address"
			case "id":
				k = "user"
			case "extra":
				b, _ := json.Marshal(v)
				v = string(b)
			}
			out[k] = fmt.Sprint(v)
		}
		if out["scy"] == "auto" {
			delete(out, "scy")
		}
		out["kind"] = "vmess"
	} else {
		u, err := url.Parse(l)
		if err != nil {
			return map[string]string{"form": l}
		}
		q := u.Query()
		for k := range q {
			out[k] = q.Get(k)
		}
		out["kind"], out["address"], out["port"], out["user"] = u.Scheme, u.Hostname(), u.Port(), u.User.String()
		if u.Scheme == "ss" { // may be written plain or as base64
			name := u.User.Username()
			if pass, two := u.User.Password(); two {
				name += ":" + pass
			} else if b, err := base64.StdEncoding.DecodeString(name); err == nil {
				name = string(b)
			} else if b, err := base64.RawURLEncoding.DecodeString(name); err == nil {
				name = string(b)
			}
			out["user"] = name
		}
	}
	if ip := net.ParseIP(out["address"]); ip != nil && ip.IsLoopback() {
		out["address"] = ownAddress
	}
	for _, k := range []string{"sid", "spx", "support-x25519mlkem768"} {
		delete(out, k)
	}
	if out["headerType"] == "none" {
		delete(out, "headerType")
	}
	if out["x_padding_bytes"] == paddingDefault {
		delete(out, "x_padding_bytes")
	}
	if e, ok := out["extra"]; ok {
		out["extra"] = extraFace(e)
	}
	for k, v := range out {
		if v == "" && k != "address" {
			delete(out, k)
		}
	}
	return out
}

// extraFace is the XHTTP part of a link without what the link says anyway,
// second names for the same thing, and the core's defaults.
func extraFace(s string) string {
	var e map[string]any
	if json.Unmarshal([]byte(s), &e) != nil {
		return s
	}
	for _, k := range []string{"mode", "sessionPlacement", "sessionKey"} {
		delete(e, k)
	}
	for k, v := range map[string]string{"xPaddingBytes": paddingDefault, "scMaxEachPostBytes": "1000000", "scMinPostsIntervalMs": "30"} {
		if e[k] == v {
			delete(e, k)
		}
	}
	if len(e) == 0 {
		return ""
	}
	b, _ := json.Marshal(e)
	return string(b)
}

// linksOf is what a subscription holds, in a fixed order.
func linksOf(body []byte) []map[string]string {
	out := []map[string]string{}
	for _, l := range rawLinks(body) {
		out = append(out, linkFace(l))
	}
	sortLinks(out)
	return out
}

func sortLinks(l []map[string]string) {
	sort.Slice(l, func(i, j int) bool { return faceKey(l[i]) < faceKey(l[j]) })
}

func faceKey(f map[string]string) string {
	b, _ := json.Marshal(f)
	return string(b)
}

func sameLinks(a, b []map[string]string) bool {
	return slices.EqualFunc(a, b, func(x, y map[string]string) bool { return maps.Equal(x, y) })
}

func rawLinks(body []byte) []string {
	text := strings.TrimSpace(string(body))
	if b, err := base64.StdEncoding.DecodeString(text); err == nil {
		text = string(b)
	} else if b, err := base64.RawStdEncoding.DecodeString(text); err == nil {
		text = string(b)
	}
	out := []string{}
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, "://") {
			out = append(out, l)
		}
	}
	return out
}

func namesOf(links []string) map[string]int {
	out := map[string]int{}
	for _, l := range links {
		if u, err := url.Parse(l); err == nil && u.Scheme != "vmess" {
			out[u.Fragment]++
		}
	}
	return out
}

func faceDiff(a, b map[string]string) []string {
	keys := maps.Clone(a)
	maps.Copy(keys, b)
	return slices.Sorted(func(yield func(string) bool) {
		for k := range keys {
			if a[k] != b[k] && !yield(k) {
				return
			}
		}
	})
}

// pairLinks puts each link of a beside the one of b that is nearest to it.
func pairLinks(a, b []map[string]string, each func(x, y map[string]string, diff []string)) {
	type pair struct {
		i, j int
		diff []string
	}
	var pairs []pair
	for i := range a {
		for j := range b {
			pairs = append(pairs, pair{i, j, faceDiff(a[i], b[j])})
		}
	}
	sort.SliceStable(pairs, func(x, y int) bool { return len(pairs[x].diff) < len(pairs[y].diff) })
	usedA, usedB := map[int]bool{}, map[int]bool{}
	for _, p := range pairs {
		if !usedA[p.i] && !usedB[p.j] {
			usedA[p.i], usedB[p.j] = true, true
			each(a[p.i], b[p.j], p.diff)
		}
	}
}

// linkDiff names what differs between two lists of links, without the values.
func linkDiff(a, b []map[string]string) string {
	if len(a) != len(b) {
		return fmt.Sprintf("%d configs instead of %d", len(b), len(a))
	}
	names := map[string]bool{}
	pairLinks(a, b, func(_, _ map[string]string, diff []string) {
		for _, k := range diff {
			names[k] = true
		}
	})
	return strings.Join(slices.Sorted(maps.Keys(names)), ", ")
}

// learnAddresses notes, by port, which address 3x-ui writes into its links
// where Shabah would write the one it was asked by. 3x-ui has several places
// to set that; what counts is what people get.
func learnAddresses(was, now []map[string]string, into map[int]string) {
	if len(was) != len(now) {
		return
	}
	pairLinks(was, now, func(x, y map[string]string, diff []string) {
		p, err := strconv.Atoi(x["port"])
		if err != nil || x["port"] != y["port"] || x["user"] != y["user"] || x["address"] == y["address"] || x["address"] == "" || x["address"] == ownAddress {
			return
		}
		if v, ok := into[p]; ok && v != x["address"] {
			into[p] = "" // not one address for all
		} else {
			into[p] = x["address"]
		}
	})
}
