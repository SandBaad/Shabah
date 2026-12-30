package service

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ---------------------------------------------------------------------------
// Traffic of the servers in Iran is limited and dear. Each tells with its
// heartbeat what went through its network cards since it was switched on; the
// differences are kept in pieces of ten minutes. The bill counts everything on
// that server, so this does too.
// ---------------------------------------------------------------------------

const (
	meterPiece = 600
	meterKeep  = 40 * 24 * time.Hour
)

type meterReport struct {
	Boot  string `json:"boot"`
	Up    uint64 `json:"up"`
	Down  uint64 `json:"down"`
	Rough bool   `json:"rough,omitempty"` // no real card: tunnels may be in it twice
}

func ownMeter() *meterReport {
	up, down, rough, err := serverTrafficRough()
	if err != nil {
		return nil
	}
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return &meterReport{Boot: strings.TrimSpace(string(b)), Up: up, Down: down, Rough: rough}
}

// takeMeter adds what an entry server used since its last word.
func takeMeter(n *model.Node, info []byte, now time.Time) error {
	if n.Role != "entry" {
		return nil
	}
	var v struct {
		Net *meterReport `json:"net"`
	}
	if json.Unmarshal(info, &v) != nil || v.Net == nil {
		return nil
	}
	r := v.Net
	return writeTx(func(tx *gorm.DB) error {
		var m model.EntryMeter
		if err := tx.Where("node_id = ?", n.Id).Limit(1).Find(&m).Error; err != nil {
			return err
		}
		up, down := int64(r.Up), int64(r.Down)
		same := m.NodeId != 0 && m.Boot == r.Boot && up >= m.Up && down >= m.Down
		first := m.NodeId == 0 || m.At == 0
		before := m.At
		if same {
			up, down = up-m.Up, down-m.Down
		} // else it started again: all it counts is new
		m.NodeId, m.Boot, m.Up, m.Down, m.At, m.Rough = n.Id, r.Boot, int64(r.Up), int64(r.Down), now.Unix(), r.Rough
		if first { // nobody knows when that was used
			up, down = 0, 0
		}
		m.SumUp, m.SumDown = m.SumUp+up, m.SumDown+down
		if m.BaseAt > before && before > 0 { // a part of it was in what the provider showed
			part := min(float64(m.BaseAt-before)/float64(max(now.Unix()-before, 1)), 1)
			m.BaseUp, m.BaseDown = m.BaseUp+int64(float64(up)*part), m.BaseDown+int64(float64(down)*part)
		}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "node_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"boot", "up", "down", "at", "rough", "sum_up", "sum_down", "base_up", "base_down"})}).Create(&m).Error; err != nil {
			return err
		}
		if up+down == 0 {
			return nil
		}
		// after a silence it is spread over the time it was used in
		last := now.Unix() / meterPiece
		pieces := min(max(last-before/meterPiece, 1), 144)
		for i := range pieces {
			row := model.EntryTraffic{NodeId: n.Id, At: (last - i) * meterPiece, Up: up / pieces, Down: down / pieces}
			if i == 0 {
				row.Up, row.Down = row.Up+up%pieces, row.Down+down%pieces
			}
			if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "node_id"}, {Name: "at"}},
				DoUpdates: clause.Assignments(map[string]any{"up": gorm.Expr("up + excluded.up"), "down": gorm.Expr("down + excluded.down")})}).Create(&row).Error; err != nil {
				return err
			}
		}
		if last != before/meterPiece {
			return tx.Where("node_id = ? AND at < ?", n.Id, now.Add(-meterKeep).Unix()).Delete(&model.EntryTraffic{}).Error
		}
		return nil
	})
}

// EntryBudget is one server in Iran and how long its traffic lasts.
type EntryBudget struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	Limit int64  `json:"limit"` // bytes a month, 0: not known
	Day   int    `json:"day"`   // it starts again on this day
	Count string `json:"count"` // both, up, down
	Used  int64  `json:"used"`  // since then
	Rate  int64  `json:"rate"`  // bytes an hour, -1: too early to say
	Over  int64  `json:"over"`  // hours the rate was measured over
	Hours int64  `json:"hours"` // left at that rate, -1: not known
	Reset int64  `json:"reset"` // when it starts again
	Age   int64  `json:"age"`   // seconds since its last word
	Rough bool   `json:"rough"`
}

func budgets() ([]EntryBudget, error) {
	db, now := database.GetDB(), time.Now()
	var ns []model.Node
	if err := db.Where("status = ? AND role = ?", "active", "entry").Order("id").Find(&ns).Error; err != nil {
		return nil, err
	}
	out := []EntryBudget{}
	for _, n := range ns {
		var m model.EntryMeter
		if err := db.Where("node_id = ?", n.Id).Limit(1).Find(&m).Error; err != nil {
			return nil, err
		}
		b, err := budgetOf(db, n, m, now)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

func budgetOf(db *gorm.DB, n model.Node, m model.EntryMeter, now time.Time) (EntryBudget, error) {
	b := EntryBudget{ID: n.Id, Name: n.Name, Limit: m.Limit, Day: max(m.Day, 1), Count: m.Count, Rate: -1, Hours: -1, Age: now.Unix() - m.At, Rough: m.Rough}
	if b.Count == "" {
		b.Count = "both"
	}
	what := map[string]string{"up": "up", "down": "down"}[b.Count]
	if what == "" {
		what = "up + down"
	}
	sum := func(from int64) (v int64, err error) {
		return v, db.Model(&model.EntryTraffic{}).Where("node_id = ? AND at >= ?", n.Id, from).Select("COALESCE(SUM(" + what + "), 0)").Scan(&v).Error
	}
	start, end := monthOf(now, b.Day)
	b.Reset = end.Unix()
	if m.BaseAt >= start.Unix() { // the owner said what the provider shows
		up, down := m.SumUp-m.BaseUp, m.SumDown-m.BaseDown
		b.Used = m.Base + map[string]int64{"both": up + down, "up": up, "down": down}[b.Count]
	} else {
		v, err := sum(start.Unix())
		if err != nil {
			return b, err
		}
		b.Used = v
	}
	var first int64
	if err := db.Model(&model.EntryTraffic{}).Where("node_id = ?", n.Id).Select("COALESCE(MIN(at), 0)").Scan(&first).Error; err != nil || first == 0 {
		return b, err
	}
	// the faster of the last hour and the last day: rather too early than too late
	for _, hours := range []int64{1, 24} {
		at := max(now.Unix()-hours*3600, first)
		if span := now.Unix() - at; span >= 1200 && (hours == 1 || span > 3600) {
			v, err := sum(at)
			if err != nil {
				return b, err
			}
			if rate := v * 3600 / span; rate > b.Rate {
				b.Rate, b.Over = rate, max(span/3600, 1)
			}
		}
	}
	if b.Limit > 0 && b.Rate >= 0 {
		if left := b.Limit - b.Used; left <= 0 {
			b.Hours = 0
		} else if b.Rate > 0 {
			b.Hours = left / b.Rate
		}
	}
	return b, nil
}

// monthOf is the month of traffic now lies in, if it starts on that day.
func monthOf(now time.Time, day int) (start, end time.Time) {
	at := func(y int, m time.Month) time.Time {
		last := time.Date(y, m+1, 0, 0, 0, 0, 0, now.Location()).Day()
		return time.Date(y, m, min(day, last), 0, 0, 0, 0, now.Location())
	}
	y, m, _ := now.Date()
	if start = at(y, m); start.After(now) {
		return at(y, m-1), start
	}
	return start, at(y, m+1)
}

// SetEntryLimit saves what the owner knows about a server's traffic. used is
// what the provider shows right now, -1 if they did not say.
func (s *ClusterService) SetEntryLimit(id int, limit int64, day int, count string, used int64) error {
	if limit < 0 || day < 1 || day > 31 || count != "both" && count != "up" && count != "down" {
		return errors.New("bad limit")
	}
	var n model.Node
	if err := database.GetDB().Where("id = ? AND status = ? AND role = ?", id, "active", "entry").First(&n).Error; err != nil {
		return ErrNodeUnknown
	}
	row := model.EntryMeter{NodeId: id, Limit: limit, Day: day, Count: count}
	set := map[string]any{"limit": limit, "day": day, "count": count}
	if used >= 0 {
		row.Base, row.BaseAt = used, time.Now().Unix()
		set["base"], set["base_at"] = row.Base, row.BaseAt
	}
	return writeTx(func(tx *gorm.DB) error {
		var m model.EntryMeter
		if err := tx.Where("node_id = ?", id).Limit(1).Find(&m).Error; err != nil {
			return err
		}
		if used >= 0 {
			set["base_up"], set["base_down"] = m.SumUp, m.SumDown
		}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "node_id"}}, DoUpdates: clause.Assignments(set)}).Create(&row).Error
	})
}
