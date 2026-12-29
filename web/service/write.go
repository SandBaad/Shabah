package service

import (
	"slices"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/gorm"
)

// writeTx runs f in one transaction that may write from the start. One that only
// reads at first is refused at its first write when somebody else wrote meanwhile;
// this one waits for its turn.
func writeTx(f func(tx *gorm.DB) error) error {
	return database.GetDB().Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE settings SET id = id WHERE 0").Error; err != nil {
			return err
		}
		return f(tx)
	})
}

// conn is the database, or the transaction this service works in.
func (s *InboundService) conn() *gorm.DB {
	if s.tx != nil {
		return s.tx
	}
	return database.GetDB()
}

// write makes a change completely or not at all. What the running core has to
// hear is left with w.later and told once everything is saved, so the core never
// knows of something that was taken back. A write inside another one is a part
// of it.
func (s *InboundService) write(f func(w *InboundService) error) (needRestart bool, err error) {
	if s.tx != nil {
		told := len(*s.after)
		err = s.tx.Transaction(func(tx *gorm.DB) error { return f(&InboundService{tx: tx, after: s.after}) })
		if err != nil {
			*s.after = (*s.after)[:told]
		}
		return false, err // the outer one tells
	}
	after := []func() bool{}
	err = writeTx(func(tx *gorm.DB) error { return f(&InboundService{tx: tx, after: &after}) })
	if err != nil {
		return false, err
	}
	for _, tell := range after {
		needRestart = tell() || needRestart
	}
	return needRestart, nil
}

// later is for inside of write: tell runs after everything is saved, and
// reports whether the core has to be restarted instead.
func (s *InboundService) later(tell func() bool) { *s.after = append(*s.after, tell) }

func (s *PersonService) conn() *gorm.DB { return s.inboundService.conn() }

func (s *PersonService) write(f func(w *PersonService) error) (bool, error) {
	return s.inboundService.write(func(w *InboundService) error { return f(&PersonService{inboundService: *w}) })
}

// JoinTraffic adds two reports of the core together.
func JoinTraffic(a, b []*xray.Traffic) []*xray.Traffic {
	if len(a) == 0 {
		return b
	}
	type key struct {
		in  bool
		tag string
	}
	at := map[key]*xray.Traffic{}
	out := []*xray.Traffic{}
	for _, t := range append(slices.Clone(a), b...) {
		k := key{t.IsInbound, t.Tag}
		if at[k] == nil {
			c := *t
			at[k] = &c
			out = append(out, &c)
			continue
		}
		at[k].Up += t.Up
		at[k].Down += t.Down
	}
	return out
}

// JoinClientTraffic is the same for clients.
func JoinClientTraffic(a, b []*xray.ClientTraffic) []*xray.ClientTraffic {
	if len(a) == 0 {
		return b
	}
	at := map[string]*xray.ClientTraffic{}
	out := []*xray.ClientTraffic{}
	for _, t := range append(slices.Clone(a), b...) {
		if at[t.Email] == nil {
			c := *t
			at[t.Email] = &c
			out = append(out, &c)
			continue
		}
		at[t.Email].Up += t.Up
		at[t.Email].Down += t.Down
	}
	return out
}
