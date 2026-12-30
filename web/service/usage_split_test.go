package service

import (
	"testing"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/xray"
)

// 3x-ui had one count per client; none of its configs gets all of it.
func TestUsageFromBeforeBelongsToNoConfig(t *testing.T) {
	const gb = int64(1) << 30
	type row struct {
		email string
		used  int64
	}
	for _, c := range []struct {
		name        string
		rows        []row
		kept, days  int64
		first, want int64 // what the first config and the rest without one have after it
	}{
		{"one count for three", []row{{"ann", 285}, {"ann_2", 10}, {"ann_3", 1}}, 0, 21, 10, 275},
		{"what was typed in by hand is no use", []row{{"ann", 40}, {"ann-Direct", 5}}, 600, 45, 40, 600},
		{"all counted here", []row{{"ann", 40}, {"ann_2", 5}}, 0, 45, 40, 0},
		{"one config only", []row{{"ann", 40}}, 0, 2, 40, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			newTestDB(t)
			db := database.GetDB()
			p := model.Person{Name: "ann", SubID: "s", Shared: true, Total: 1000 * gb, KeptDown: c.kept * gb}
			must(t, db.Create(&p).Error)
			sum := c.kept
			for i, r := range append(c.rows, row{"bob", 1}, row{"bob_2", 1}) {
				x := xray.ClientTraffic{InboundId: i + 1, Email: r.email, Down: r.used * gb, Enable: true, Total: 1000 * gb}
				if i < len(c.rows) {
					x.PersonId, sum = p.Id, sum+r.used
				}
				must(t, db.Create(&x).Error)
			}
			must(t, db.Create(&model.PersonDay{PersonId: p.Id, Day: "2026-12-28", Down: c.days * gb}).Error)
			for range 2 { // once is enough
				SplitOldUsage()
				var f xray.ClientTraffic
				must(t, db.Where("email = ?", "ann").First(&f).Error)
				must(t, db.First(&p, p.Id).Error)
				if f.Up+f.Down != c.first*gb || p.KeptUp+p.KeptDown != c.want*gb {
					t.Errorf("first %d, want %d; without a config %d, want %d", (f.Up+f.Down)/gb, c.first, (p.KeptUp+p.KeptDown)/gb, c.want)
				}
				var all int64
				must(t, db.Raw("SELECT SUM(up + down) FROM client_traffics WHERE person_id = ?", p.Id).Scan(&all).Error)
				if all+p.KeptUp+p.KeptDown != sum*gb {
					t.Error("the total changed")
				}
			}
		})
	}
}
