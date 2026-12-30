package service

import (
	"regexp"
	"strings"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/gorm"
)

// Names given to the second and further configs of a client that came over
// from 3x-ui: its own name, an underscore and a number.
var cameOver = regexp.MustCompile(`^(.+)_[2-9][0-9]*$`)

// SplitOldUsage puts right where usage from 3x-ui is shown. 3x-ui has one count
// per client for all its inbounds, and the takeover wrote all of it to the first
// config. How much of it was which config nobody knows, so it is shown by
// itself. Totals and quotas stay what they are. Done once.
func SplitOldUsage() {
	set := &SettingService{}
	if v, _ := set.getString("usageSplit"); v != "" || LoadNodeIdentity() != nil {
		return
	}
	if err := writeTx(splitOldUsage); err != nil {
		logger.Warning("usage from 3x-ui: ", err)
	}
}

func splitOldUsage(tx *gorm.DB) error {
	if err := saveSettingTx(tx, "usageSplit", "done"); err != nil {
		return err
	}
	var rows []xray.ClientTraffic
	if err := tx.Order("id").Find(&rows).Error; err != nil {
		return err
	}
	names, came := map[string]bool{}, false
	for _, r := range rows {
		names[r.Email] = true
	}
	of := map[int][]xray.ClientTraffic{}
	for _, r := range rows {
		m := cameOver.FindStringSubmatch(r.Email)
		came = came || m != nil && names[m[1]]
		of[r.PersonId] = append(of[r.PersonId], r)
	}
	if !came {
		return nil
	}
	var people []model.Person
	if err := tx.Find(&people).Error; err != nil {
		return err
	}
	for _, p := range people {
		// who has one config, and always had, needs nothing told apart
		if len(of[p.Id]) == 0 || len(of[p.Id]) == 1 && p.KeptUp+p.KeptDown == 0 {
			continue
		}
		var first *xray.ClientTraffic
		var sum int64
		for i := range of[p.Id] {
			r := &of[p.Id][i]
			if sum += r.Up + r.Down; first == nil || strings.HasPrefix(first.Email, r.Email+"_") {
				first = r
			}
			for _, o := range of[p.Id] {
				if m := cameOver.FindStringSubmatch(o.Email); m != nil && m[1] == r.Email {
					first = r
				}
			}
		}
		if first.Total > 0 && !p.Shared { // it has a quota of its own, which goes by its count
			continue
		}
		var counted int64 // here, day by day
		if err := tx.Raw("SELECT COALESCE(SUM(up + down), 0) FROM person_days WHERE person_id = ?", p.Id).Scan(&counted).Error; err != nil {
			return err
		}
		all := first.Up + first.Down
		// at most this much of it was counted here; what other configs used is known
		old := all - max(min(counted-(sum-all), all), 0)
		if old < 1<<30 {
			continue
		}
		up := int64(float64(first.Up) * (float64(old) / float64(all)))
		down := old - up
		if err := tx.Model(&xray.ClientTraffic{}).Where("id = ?", first.Id).Updates(map[string]any{"up": first.Up - up, "down": first.Down - down}).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.Person{}).Where("id = ?", p.Id).Updates(map[string]any{"kept_up": gorm.Expr("kept_up + ?", up), "kept_down": gorm.Expr("kept_down + ?", down)}).Error; err != nil {
			return err
		}
	}
	return nil
}
