package service

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

// What the admin can be told about.
const (
	EventLogin      = "login"
	EventLoginFail  = "loginFail"
	EventCPU        = "cpu"
	EventMemory     = "memory"
	EventXrayDown   = "xrayDown"
	EventNodeDown   = "nodeDown"
	EventClientOver = "clientOver"
	EventClientSoon = "clientSoon"
	EventReach      = "reach"
)

// how long the same thing is not reported again
var notifyPause = map[string]time.Duration{EventLogin: 0, EventLoginFail: 10 * time.Minute, EventCPU: time.Hour, EventMemory: time.Hour, EventXrayDown: 10 * time.Minute, EventNodeDown: 10 * time.Minute, EventClientOver: time.Hour, EventClientSoon: time.Hour, EventReach: 30 * time.Minute}

var notifyWords = map[string][2]string{ // English, Persian
	EventLogin:      {"Somebody logged in to the panel", "ورود به پنل"},
	EventLoginFail:  {"A failed login to the panel", "تلاش ناموفق برای ورود به پنل"},
	EventCPU:        {"The processor is busy", "پردازنده زیر بار است"},
	EventMemory:     {"Memory is almost full", "حافظه رو به پر شدن است"},
	EventXrayDown:   {"Xray stopped", "ایکس‌ری متوقف شد"},
	EventNodeDown:   {"A server does not report any more", "یک سرور دیگر گزارش نمی‌دهد"},
	EventClientOver: {"A client ran out", "زمان یا حجم یک کاربر تمام شد"},
	EventClientSoon: {"A client is about to run out", "زمان یا حجم یک کاربر رو به پایان است"},
	EventReach:      {"Signs of filtering", "نشانه‌ی فیلترینگ"},
}

type notice struct {
	event, subject, text string
	mail, telegram       bool
}

type notifier struct {
	mu    sync.Mutex
	last  map[string]time.Time
	queue chan notice
	once  sync.Once

	nodes   map[int]bool // servers known to be up
	over    map[int]bool // clients known to have run out
	soon    map[int]bool // clients known to be close to it
	xrayWas bool
}

var notices = &notifier{last: map[string]time.Time{}, queue: make(chan notice, 50)}

func (s *SettingService) eventsOf(key string) []string {
	v, _ := s.getString(key)
	return strings.Split(v, ",")
}

// Notify tells the admin on every channel chosen for the event. key separates
// different causes, so that one does not silence another.
func Notify(event, key, detail string) {
	set := SettingService{}
	on, _ := set.getBool("smtpEnable")
	n := notice{event: event, mail: on && slices.Contains(set.eventsOf("smtpEvents"), event), telegram: slices.Contains(set.eventsOf("tgEvents"), event) && (&Tgbot{}).IsRunning()}
	if !n.mail && !n.telegram {
		return
	}
	notices.mu.Lock()
	id := event + " " + key
	if t, ok := notices.last[id]; ok && time.Since(t) < notifyPause[event] {
		notices.mu.Unlock()
		return
	}
	for k, t := range notices.last {
		if time.Since(t) > 2*time.Hour {
			delete(notices.last, k)
		}
	}
	notices.last[id] = time.Now()
	notices.mu.Unlock()

	lang := 0
	if l, _ := set.GetTgLang(); strings.HasPrefix(l, "fa") {
		lang = 1
	}
	name := (&ClusterService{}).SelfName()
	if name == "" {
		name, _ = os.Hostname()
	}
	n.subject = notifyWords[event][lang]
	n.text = n.subject + "\n\n" + detail + "\n" + name + "\n" + time.Now().Format("2006-01-02 15:04:05")
	notices.once.Do(func() { go notices.deliver() })
	select {
	case notices.queue <- n:
	default: // a flood: the oldest are being sent, the rest say nothing new
	}
}

func (q *notifier) deliver() {
	for n := range q.queue {
		if n.telegram {
			(&Tgbot{}).SendMsgToTgbotAdmins(strings.NewReplacer("<", "&lt;", ">", "&gt;", "&", "&amp;").Replace(n.text))
		}
		if n.mail {
			if err := (&SettingService{}).MailConfig().Send(n.subject, n.text); err != nil {
				logger.Warning("notification not sent: ", err)
			}
		}
	}
}

func (s *SettingService) wants(event string) bool {
	return slices.Contains(s.eventsOf("smtpEvents"), event) || slices.Contains(s.eventsOf("tgEvents"), event)
}

// WatchForNotices looks once a minute for what nobody else reports.
func WatchForNotices() {
	s, q := &SettingService{}, notices
	limit := func(key string) float64 { n, _ := s.getInt(key); return float64(n) }
	if s.wants(EventCPU) {
		if p, err := cpu.Percent(3*time.Second, false); err == nil && limit("notifyCpu") > 0 && p[0] >= limit("notifyCpu") {
			Notify(EventCPU, "", fmt.Sprintf("CPU: %.0f%%", p[0]))
		}
	}
	if s.wants(EventMemory) {
		if m, err := mem.VirtualMemory(); err == nil && limit("notifyMemory") > 0 && m.UsedPercent >= limit("notifyMemory") {
			Notify(EventMemory, "", fmt.Sprintf("RAM: %.0f%%", m.UsedPercent))
		}
	}
	x := &XrayService{}
	running := x.IsXrayRunning()
	if q.xrayWas && !running && x.GetXrayErr() != nil { // stopped by itself, not by the admin
		Notify(EventXrayDown, "", x.GetXrayResult())
	}
	q.xrayWas = running
	if s.wants(EventNodeDown) {
		q.watchNodes()
	} else {
		q.nodes = nil
	}
	if s.wants(EventClientOver) || s.wants(EventClientSoon) {
		q.watchClients(s)
	} else {
		q.over, q.soon = nil, nil
	}
}

func (q *notifier) watchNodes() {
	var ns []model.Node
	if database.GetDB().Where("status = ?", "active").Find(&ns).Error != nil {
		return
	}
	up := map[int]bool{}
	for _, n := range ns {
		if up[n.Id] = time.Since(time.Unix(n.LastSeen, 0)) < 3*time.Minute; !up[n.Id] && q.nodes[n.Id] {
			Notify(EventNodeDown, n.Name, n.Name)
		}
	}
	q.nodes = up
}

func (q *notifier) watchClients(s *SettingService) {
	l, err := (&PersonService{}).List()
	if err != nil {
		return
	}
	days, _ := s.GetExpireDiff()
	gigs, _ := s.GetTrafficDiff()
	over, soon := clientStates(l, time.Now(), days, gigs)
	for _, v := range l {
		// the first look only learns how things are
		if q.over != nil && over[v.Id] && !q.over[v.Id] {
			Notify(EventClientOver, v.Name, v.Name)
		}
		if q.soon != nil && soon[v.Id] && !q.soon[v.Id] && !q.over[v.Id] {
			Notify(EventClientSoon, v.Name, v.Name)
		}
	}
	q.over, q.soon = over, soon
}

// clientStates tells who has run out and who is close to it, with the same
// limits the Clients page uses for its warning color.
func clientStates(l []PersonView, now time.Time, days, gigs int) (over, soon map[int]bool) {
	over, soon = map[int]bool{}, map[int]bool{}
	for _, v := range l {
		if !v.Enable {
			continue
		}
		in := v.input()
		used := v.Up + v.Down
		left := time.UnixMilli(in.ExpiryTime).Sub(now)
		switch {
		case !v.Active || in.ExpiryTime > 0 && left <= 0 || in.Total > 0 && used >= in.Total:
			over[v.Id] = true
		case in.ExpiryTime > 0 && left < time.Duration(days)*24*time.Hour || in.Total > 0 && in.Total-used < int64(gigs)<<30:
			soon[v.Id] = true
		}
	}
	return over, soon
}
