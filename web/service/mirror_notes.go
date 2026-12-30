package service

import (
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/alireza0/x-ui/database/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ---------------------------------------------------------------------------
// What people did while they were on the backup, beyond the traffic: a new
// device fetched its configs there, or somebody pressed the button for ads on
// their page. The backup notes it until the main panel has it, and the main
// panel adds it to what it knows. A device that is known there, blocked or
// not, stays as it is there: a block is never undone this way.
// ---------------------------------------------------------------------------

const (
	noteDevice = "device"
	noteAds    = "ads"
	noteBatch  = 200
)

// mirrorNote is one of them on its way to the main panel.
type mirrorNote struct {
	Id     int                 `json:"id"` // the backup's own number for it
	Event  string              `json:"event"`
	Kind   string              `json:"kind"`
	Person int                 `json:"person"`
	Sub    string              `json:"sub"` // a person's number alone could mean somebody else by now
	At     int64               `json:"at"`
	Ads    int                 `json:"ads,omitempty"`
	Key    string              `json:"key,omitempty"`
	Device *model.PersonDevice `json:"device,omitempty"`
}

// noteForMain keeps one on the backup. On any other server it does nothing.
func noteForMain(tx *gorm.DB, kind string, person int, key string) error {
	if !MirrorOn() {
		return nil
	}
	n := model.MirrorNote{Kind: kind, PersonId: person, Key: key, At: time.Now().UnixMilli(), Event: cryptorand.Text()}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "kind"}, {Name: "person_id"}, {Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"at", "event"})}).Create(&n).Error
}

// notesForMain are the oldest that the main panel has not confirmed.
func notesForMain(tx *gorm.DB, limit int) ([]mirrorNote, error) {
	var rows []model.MirrorNote
	if err := tx.Order("id").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := []mirrorNote{}
	for _, r := range rows {
		n := mirrorNote{Id: r.Id, Kind: r.Kind, Person: r.PersonId, At: r.At, Key: r.Key, Event: r.Event}
		var p model.Person
		err := tx.First(&p, r.PersonId).Error
		if err == nil && r.Kind == noteDevice {
			d := model.PersonDevice{}
			if err = tx.Where("person_id = ? AND key = ?", r.PersonId, r.Key).First(&d).Error; err == nil {
				n.Device = &d
			}
		}
		if errors.Is(err, gorm.ErrRecordNotFound) { // the person or the device is gone
			if err := tx.Delete(&model.MirrorNote{}, r.Id).Error; err != nil {
				return nil, err
			}
			continue
		} else if err != nil {
			return nil, err
		}
		n.Sub, n.Ads = p.SubID, p.Ads
		out = append(out, n)
	}
	return out, nil
}

// notesTaken forgets what the main panel has, unless it was changed since.
func notesTaken(sent []mirrorNote, taken []int) error {
	if len(taken) == 0 {
		return nil
	}
	event := map[int]string{}
	for _, n := range sent {
		event[n.Id] = n.Event
	}
	return writeTx(func(tx *gorm.DB) error {
		for _, id := range taken {
			if err := tx.Where("id = ? AND event = ?", id, event[id]).Delete(&model.MirrorNote{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (n *mirrorNote) event() string {
	if n.Event != "" {
		return n.Event
	}
	return fmt.Sprintln(n.Kind, n.Person, n.Sub, n.Key, n.Ads, n.At)
}

// samePerson finds who a note is about, by number and subscription.
func samePerson(tx *gorm.DB, n mirrorNote) (*model.Person, error) {
	var p model.Person
	err := tx.Where("id = ? AND sub_id = ?", n.Person, n.Sub).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &p, err
}

// addDevice adds a device to a person unless it is known already.
func addDevice(tx *gorm.DB, person int, key string, d model.PersonDevice) error {
	var n int64
	q := tx.Model(&model.PersonDevice{}).Where("person_id = ?", person)
	same := q.Session(&gorm.Session{}).Where("key = ?", key)
	if !d.Exact && d.UserAgent != "" { // an app without a device id is known by what it calls itself
		same = q.Session(&gorm.Session{}).Where("key = ? OR (exact = ? AND user_agent = ?)", key, false, d.UserAgent)
	}
	if err := same.Count(&n).Error; err != nil || n > 0 {
		return err
	}
	if err := q.Session(&gorm.Session{}).Count(&n).Error; err != nil || n >= 100 {
		return err
	}
	return tx.Create(&model.PersonDevice{PersonId: person, Key: key, Exact: d.Exact, Model: clean(d.Model, 80), OS: clean(d.OS, 40), OSVersion: clean(d.OSVersion, 40),
		App: clean(d.App, 60), UserAgent: clean(d.UserAgent, 200), LastIP: clean(d.LastIP, 45), Fetches: max(d.Fetches, 1), FirstSeen: d.FirstSeen, LastSeen: d.LastSeen}).Error
}

// takeNotes is the main panel's part. It returns the numbers of those that need
// not be sent again. What a note does and the receipt for it are one write, so a
// note that comes twice does nothing the second time, whatever was decided here
// in between.
//
// Two devices that each took the last free place, one here and one there, are
// both kept: nobody loses what they were given. No further one gets in, and
// the client's page shows that there is one too many.
func takeNotes(notes []mirrorNote) ([]int, error) {
	taken := []int{}
	ads := false
	err := writeTx(func(tx *gorm.DB) error {
		for _, n := range notes[:min(len(notes), noteBatch)] {
			res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.MirrorReceipt{Event: n.event(), At: time.Now().Unix()})
			if res.Error != nil {
				return res.Error
			}
			if taken = append(taken, n.Id); res.RowsAffected == 0 {
				continue
			}
			p, err := samePerson(tx, n)
			if err != nil {
				return err
			}
			switch {
			case p == nil:
			case n.Kind == noteDevice && n.Device != nil && n.Key != "" && len(n.Key) <= 128:
				if err := addDevice(tx, p.Id, n.Key, *n.Device); err != nil {
					return err
				}
			case n.Kind == noteAds && n.Ads != 0 && n.Ads != p.Ads && n.At > p.AdsAt:
				if err := tx.Model(p).Updates(map[string]any{"ads": n.Ads, "ads_at": n.At}).Error; err != nil {
					return err
				}
				ads = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if ads {
		AdFilter.changed()
	}
	return taken, nil
}

// keepNotes puts what the main panel has not confirmed back into a new copy.
func keepNotes(tx *gorm.DB, notes []mirrorNote) error {
	for _, n := range notes {
		p, err := samePerson(tx, n)
		if err != nil {
			return err
		}
		switch {
		case p == nil:
			err = tx.Delete(&model.MirrorNote{}, n.Id).Error
		case n.Kind == noteDevice && n.Device != nil:
			err = addDevice(tx, p.Id, n.Key, *n.Device)
		case n.Kind == noteAds && n.Ads != 0:
			err = tx.Model(p).Update("ads", n.Ads).Error
		}
		if err != nil {
			return err
		}
	}
	return nil
}
