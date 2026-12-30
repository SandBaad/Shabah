package sub

import (
	"encoding/json"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"

	"github.com/gin-gonic/gin"
)

// A subscription is a few clients out of long lists. The lists are kept sorted
// by subscription, each together with the text it was read from: it is good for
// exactly that text, so nothing has to say when a list changed.
type clientList struct {
	of   string
	rest map[string]json.RawMessage // the settings without the clients
	by   map[string][]listed
}

type listed struct {
	Email string `json:"email"`
	SubID string `json:"subId"`
	raw   json.RawMessage
}

var clientLists = struct {
	sync.RWMutex
	of map[int]*clientList
}{of: map[int]*clientList{}}

func clientListOf(in *model.Inbound) (*clientList, error) {
	clientLists.RLock()
	l := clientLists.of[in.Id]
	clientLists.RUnlock()
	if l != nil && l.of == in.Settings {
		return l, nil
	}
	clientLists.Lock()
	defer clientLists.Unlock()
	if l = clientLists.of[in.Id]; l != nil && l.of == in.Settings {
		return l, nil // somebody else just read it
	}
	delete(clientLists.of, in.Id)
	l = &clientList{of: in.Settings, by: map[string][]listed{}}
	if err := json.Unmarshal([]byte(in.Settings), &l.rest); err != nil {
		return nil, err
	}
	var raw []json.RawMessage
	if len(l.rest["clients"]) > 0 {
		if err := json.Unmarshal(l.rest["clients"], &raw); err != nil {
			return nil, err
		}
	}
	delete(l.rest, "clients")
	for _, r := range raw {
		c := listed{raw: r}
		if err := json.Unmarshal(r, &c); err != nil {
			return nil, err
		}
		l.by[c.SubID] = append(l.by[c.SubID], c)
	}
	clientLists.of[in.Id] = l
	return l, nil
}

// forgetLists drops the lists of inbounds that are gone or off.
func forgetLists(there []*model.Inbound) {
	clientLists.RLock()
	extra := len(clientLists.of) > len(there)
	clientLists.RUnlock()
	if !extra {
		return
	}
	clientLists.Lock()
	defer clientLists.Unlock()
	is := map[int]bool{}
	for _, in := range there {
		is[in.Id] = true
	}
	maps.DeleteFunc(clientLists.of, func(id int, _ *clientList) bool { return !is[id] })
}

// getInboundsBySubId gives the inbounds of a subscription, each with only that
// subscription's clients in it.
func (s *SubService) getInboundsBySubId(subId string) ([]*model.Inbound, error) {
	db := database.GetDB()
	var all, out []*model.Inbound
	if err := db.Where("enable = ? AND protocol IN ?", true,
		[]string{"vmess", "vless", "trojan", "shadowsocks", "hysteria", "masque"}).Order("id").Find(&all).Error; err != nil {
		return nil, err
	}
	forgetLists(all)
	for _, in := range all {
		l, err := clientListOf(in)
		if err != nil { // the others still work
			logger.Warningf("subscription: the clients of inbound %q cannot be read: %v", in.Tag, err)
			continue
		}
		mine := l.by[subId]
		if len(mine) == 0 {
			continue
		}
		raw, emails := []json.RawMessage{}, []string{}
		for _, c := range mine {
			raw, emails = append(raw, c.raw), append(emails, c.Email)
		}
		set := maps.Clone(l.rest)
		if set["clients"], err = json.Marshal(raw); err != nil {
			return nil, fmt.Errorf("inbound %q: %w", in.Tag, err)
		}
		text, err := json.Marshal(set)
		if err != nil {
			return nil, fmt.Errorf("inbound %q: %w", in.Tag, err)
		}
		in.Settings = string(text)
		if err := db.Where("inbound_id = ? AND email IN ?", in.Id, emails).Find(&in.ClientStats).Error; err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, nil
}

// Answers are made a few at a time, so that everybody refreshing at once does
// not take all the memory.
const (
	answersAtOnce = 32
	answersWait   = 2000
)

var (
	answering = make(chan struct{}, answersAtOnce)
	waiting   atomic.Int32
)

func oneAtATime(c *gin.Context) {
	if waiting.Add(1) > answersWait {
		waiting.Add(-1)
		c.Header("Retry-After", "10")
		c.AbortWithStatus(503)
		return
	}
	select {
	case answering <- struct{}{}:
		waiting.Add(-1)
	case <-c.Request.Context().Done(): // gone
		waiting.Add(-1)
		c.Abort()
		return
	}
	defer func() { <-answering }()
	c.Next()
}
