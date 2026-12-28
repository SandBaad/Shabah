package service

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

// PersonBulk is one change for many people at once.
type PersonBulk struct {
	Ids      []int   `json:"ids"`
	Action   string  `json:"action"` // enable, disable, reset, delete, group, extend, attach, detach
	Group    string  `json:"group"`
	Days     int     `json:"days"`      // added to the end date; negative shortens
	GB       float64 `json:"gb"`        // added to the quota; negative reduces
	Inbounds []int   `json:"inbounds"`  // for attach and detach
	Fresh    bool    `json:"freshKeys"` // attach: see PersonInput
}

var (
	ErrBulkNobody = errors.New("nobody is chosen")
	ErrBulkAction = errors.New("unknown action")
)

// cleanGroup is the group's name as it is kept: one line, at most 32 characters.
func cleanGroup(name string) string {
	return strings.TrimSpace(truncateRunes(strings.Join(strings.Fields(name), " "), 32))
}

// Bulk applies one change to everyone chosen and says how many it reached.
// Whoever has no end date or no quota keeps it that way when these are extended.
func (s *PersonService) Bulk(b PersonBulk) (restart bool, done int, err error) {
	if len(b.Ids) == 0 {
		return false, 0, ErrBulkNobody
	}
	each := map[string]func(int) (bool, error){
		"enable":  func(id int) (bool, error) { return s.SetEnable(id, true) },
		"disable": func(id int) (bool, error) { return s.SetEnable(id, false) },
		"reset":   s.ResetTraffic,
		"delete":  s.Delete,
	}[b.Action]
	if each == nil {
		return s.bulkEdit(b)
	}
	for _, id := range b.Ids {
		r, e := each(id)
		restart = restart || r
		if e != nil {
			err = errors.Join(err, e)
		} else {
			done++
		}
	}
	return restart, done, err
}

func (s *PersonService) bulkEdit(b PersonBulk) (restart bool, done int, err error) {
	personMu.Lock()
	defer personMu.Unlock()
	if b.Action == "group" {
		r := database.GetDB().Model(&model.Person{}).Where("id IN ?", b.Ids).Update("group_name", cleanGroup(b.Group))
		return false, int(r.RowsAffected), r.Error
	}
	list, err := s.views()
	if err != nil {
		return false, 0, err
	}
	for _, v := range list {
		if !slices.Contains(b.Ids, v.Id) {
			continue
		}
		in := v.input()
		switch b.Action {
		case "extend":
			in.ExpiryTime, in.Total = extendTime(in.ExpiryTime, b.Days), extendQuota(in.Total, b.GB)
			if in.ExpiryTime == v.input().ExpiryTime && in.Total == v.input().Total {
				continue // nothing to extend
			}
		case "attach":
			in.FreshKeys = b.Fresh
			for _, id := range b.Inbounds {
				if !slices.Contains(in.Inbounds, id) {
					in.Inbounds = append(in.Inbounds, id)
				}
			}
		case "detach":
			in.Inbounds = slices.DeleteFunc(in.Inbounds, func(id int) bool { return slices.Contains(b.Inbounds, id) })
		default:
			return false, 0, ErrBulkAction
		}
		if len(in.Inbounds) == len(v.Configs) && b.Action != "extend" {
			continue
		}
		r, _, e := s.save(in)
		restart = restart || r
		if e != nil {
			err = errors.Join(err, errors.New(v.Name+": "+e.Error()))
		} else {
			done++
		}
	}
	return restart, done, err
}

func extendTime(end int64, days int) int64 {
	step := int64(days) * 24 * int64(time.Hour/time.Millisecond)
	switch {
	case end == 0 || days == 0:
		return end
	case end < 0: // so long after first use
		return min(end-step, -int64(time.Hour/time.Millisecond))
	}
	if now := time.Now().UnixMilli(); end < now && days > 0 {
		end = now // already over: the days count from today
	}
	return max(end+step, 1)
}

func extendQuota(total int64, gb float64) int64 {
	if total <= 0 || gb == 0 {
		return total
	}
	return max(total+int64(gb*(1<<30)), 1)
}

// input is the person as the form would send it back unchanged. Limits that
// each config still had for itself become the shared ones.
func (v PersonView) input() PersonInput {
	in := PersonInput{Id: v.Id, Name: v.Name, Enable: v.Enable, Total: v.Total, ExpiryTime: v.ExpiryTime, Reset: v.Reset, LimitIP: v.LimitIP,
		DeviceLimit: v.DeviceLimit, TgID: v.TgID, SubID: v.SubID, Note: v.Note, Group: v.Group, UUID: v.UUID, Password: v.Password, Inbounds: []int{}}
	sum, last, dated := int64(0), int64(0), len(v.Configs) > 0
	for _, c := range v.Configs {
		in.Inbounds = append(in.Inbounds, c.InboundId)
		if c.Total <= 0 || sum < 0 {
			sum = -1
		} else {
			sum += c.Total
		}
		dated = dated && c.Expiry > 0
		last = max(last, c.Expiry)
	}
	if !v.Shared {
		in.Total = max(sum, 0)
		if dated {
			in.ExpiryTime = last
		}
	}
	return in
}

// RenameGroup gives a group another name; an empty one dissolves the group.
func (s *PersonService) RenameGroup(from, to string) error {
	personMu.Lock()
	defer personMu.Unlock()
	return database.GetDB().Model(&model.Person{}).Where("group_name = ?", cleanGroup(from)).Update("group_name", cleanGroup(to)).Error
}

// ClearRecords empties the list of devices or addresses of a person. What is
// blocked stays, or it could simply come back.
func (s *PersonService) ClearRecords(id int, what string) error {
	db := database.GetDB().Where("person_id = ? AND blocked = ?", id, false)
	switch what {
	case "devices":
		return db.Delete(&model.PersonDevice{}).Error
	case "ips":
		return db.Delete(&model.PersonIP{}).Error
	}
	return ErrBulkAction
}
