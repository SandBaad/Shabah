package sub

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"

	"github.com/gin-gonic/gin"
)

// manyPeople makes n people with a config in each of four inbounds.
func manyPeople(t testing.TB, n int) {
	t.Helper()
	if err := database.InitDB(filepath.Join(t.TempDir(), "x.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	pp := make([]model.Person, n)
	for p := range pp {
		pp[p] = model.Person{Name: fmt.Sprint("p", p), SubID: subOf(p), Shared: p%2 == 0, Total: 1 << 30, DeviceLimit: 3}
	}
	ok := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	ok(db.CreateInBatches(&pp, 200).Error)
	for i := 1; i <= 4; i++ {
		cl, tr := make([]string, n), make([]xray.ClientTraffic, n)
		for p := range n {
			e := fmt.Sprintf("p%d-%d", p, i)
			cl[p] = fmt.Sprintf(`{"id":"00000000-0000-4000-8000-%012d","email":"%s","enable":true,"flow":"","subId":"%s"}`, p*10+i, e, subOf(p))
			tr[p] = xray.ClientTraffic{InboundId: i, Email: e, Enable: true, Down: int64(p), PersonId: pp[p].Id}
		}
		ok(db.Create(&model.Inbound{Tag: fmt.Sprint("t", i), Port: 9000 + i, Enable: true, Protocol: model.VLESS,
			Settings:       `{"clients":[` + strings.Join(cl, ",") + `],"decryption":"none"}`,
			StreamSettings: `{"network":"tcp","security":"none"}`}).Error)
		ok(db.CreateInBatches(&tr, 200).Error)
	}
}

func subOf(p int) string { return fmt.Sprintf("s%015d", p) }

func TestListsFollowEveryChange(t *testing.T) {
	manyPeople(t, 20)
	db, s := database.GetDB(), NewSubService(false, "-ieo")
	get := func(p int) string {
		l, _, err := s.GetSubs(subOf(p), "vpn.example.com")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(l, "\n")
	}
	set := func(id int, from, to string) {
		var in model.Inbound
		db.First(&in, id)
		text := strings.Replace(in.Settings, from, to, 1)
		if text == in.Settings {
			t.Fatalf("%q is not there", from)
		}
		if err := db.Model(&in).Update("settings", text).Error; err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(get(9), "vless://"); n != 4 {
		t.Fatal(n, "links")
	}
	set(3, "000000000093", "000000099999") // written past the panel, as a copy or an old database would
	if l := get(9); strings.Contains(l, "000000000093") || !strings.Contains(l, "000000099999") {
		t.Error("an old key", l)
	}
	set(3, `"email":"p9-3","enable":true`, `"email":"p9-3","enable":false`)
	if n := strings.Count(get(9), "vless://"); n != 3 {
		t.Error(n, "links after one was switched off")
	}
	set(2, `"subId":"`+subOf(9)+`"`, `"subId":"`+subOf(8)+`"`)
	if a, b := strings.Count(get(9), "vless://"), strings.Count(get(8), "vless://"); a != 2 || b != 5 {
		t.Error(a, b, "links after one moved to somebody else")
	}
	db.Model(&model.Inbound{}).Where("id = 1").Update("settings", "{broken")
	if n := strings.Count(get(8), "vless://"); n != 4 {
		t.Error(n, "links with one inbound unreadable")
	}
	db.Delete(&model.Inbound{}, 4)
	db.Model(&model.Inbound{}).Where("id = 3").Update("enable", false)
	get(8)
	if len(clientLists.of) != 1 {
		t.Error(len(clientLists.of), "lists kept for one inbound that can be read")
	}
}

func TestListsWhileChanging(t *testing.T) {
	manyPeople(t, 50)
	db, s := database.GetDB(), NewSubService(false, "-ieo")
	stop := make(chan bool)
	go func() {
		defer close(stop)
		for i := range 40 {
			var in model.Inbound
			db.First(&in, 1+i%4)
			db.Model(&in).Update("settings", strings.Replace(in.Settings, `"decryption":"none"`, fmt.Sprintf(`"decryption":"none","n%d":1`, i), 1))
		}
	}()
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for p := w; ; p = (p + 7) % 50 {
				if l, _, err := s.GetSubs(subOf(p), "h"); err != nil || len(l) != 4 || !strings.Contains(l[0], fmt.Sprintf("%012d", p*10+1)) {
					t.Error(p, len(l), err)
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		})
	}
	wg.Wait()
}

// everybody refreshes at once, over the real handler with its device check
func TestEverybodyAtOnce(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	for _, n := range []int{10, 100, 500} {
		manyPeople(t, n)
		e := gin.New()
		NewSUBController(e.Group("/"), "/s/", "/j/", true, true, "-ieo", "12", "", "", Look{})
		srv := httptest.NewServer(e)
		var wg sync.WaitGroup
		var mu sync.Mutex
		bad, worst, at := 0, time.Duration(0), time.Now()
		for p := range n {
			wg.Go(func() {
				t0 := time.Now()
				r, _ := http.NewRequest("GET", srv.URL+"/s/"+subOf(p), nil)
				r.Header.Set("User-Agent", "v2rayNG/1.10")
				r.Header.Set("X-HWID", fmt.Sprint("phone-", p))
				resp, err := http.DefaultClient.Do(r)
				mu.Lock()
				defer mu.Unlock()
				worst = max(worst, time.Since(t0))
				if err != nil || resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Subscription-Userinfo"), "total=") {
					bad++
				}
				if err == nil {
					resp.Body.Close()
				}
			})
		}
		wg.Wait()
		t.Logf("%d people at once: %v, slowest %v, failed %d", n, time.Since(at).Round(time.Millisecond), worst.Round(time.Millisecond), bad)
		if bad > 0 {
			t.Fail()
		}
		srv.Close()
	}
}
