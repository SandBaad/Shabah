package database

import (
	"errors"
	"os"
	"sync/atomic"
	"time"
)

// ErrRestoring is the answer while a restore is being tried out.
var ErrRestoring = errors.New("a backup is being restored")

var restoring atomic.Bool

// Restoring: the database may be put back in a moment, so nobody is judged by
// what is in it now.
func Restoring() bool { return restoring.Load() }

// kept is where the database from before waits until the restored one has
// proved itself. As long as it is there, the restore is not finished.
func kept(dbPath string) string { return dbPath + ".before-restore" }

// SwapIn puts newFile in the place of the open database, which waits under
// another name until Settle or SwapBack. The database is closed afterwards.
func SwapIn(dbPath, newFile string) error {
	restoring.Store(true)
	fail := func(err error) error {
		restoring.Store(false)
		return errors.Join(err, InitDB(dbPath))
	}
	if err := CloseDB(); err != nil {
		return fail(err)
	}
	// what a transaction left beside the file belongs to it alone
	for end := time.Now().Add(3 * time.Second); beside(dbPath); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			return fail(errors.New("the database is in use, try again in a moment"))
		}
	}
	dropBeside(dbPath)
	if err := os.Rename(dbPath, kept(dbPath)); err != nil {
		return fail(err)
	}
	if err := os.Rename(newFile, dbPath); err != nil {
		return errors.Join(err, SwapBack(dbPath))
	}
	return nil
}

// Settle keeps the restored database.
func Settle(dbPath string) error {
	if err := os.Remove(kept(dbPath)); err != nil {
		return err
	}
	restoring.Store(false)
	return nil
}

// SwapBack opens the database from before again.
func SwapBack(dbPath string) error {
	defer restoring.Store(false)
	_ = CloseDB()
	if err := UndoRestore(dbPath); err != nil {
		return err
	}
	return InitDB(dbPath)
}

// UndoRestore is for a restore that did not get to its end, for instance
// because the power went. The panel calls it before it opens the database.
func UndoRestore(dbPath string) error {
	if _, err := os.Stat(kept(dbPath)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	dropBeside(dbPath)
	return os.Rename(kept(dbPath), dbPath)
}

func beside(dbPath string) bool {
	for _, x := range []string{"-journal", "-wal"} {
		if st, err := os.Stat(dbPath + x); err == nil && st.Size() > 0 {
			return true
		}
	}
	return false
}

func dropBeside(dbPath string) {
	for _, x := range []string{"-journal", "-wal", "-shm"} {
		_ = os.Remove(dbPath + x)
	}
}
