package database

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path"
	"runtime"
	"strconv"
	"sync/atomic"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database/migrations"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/util/common"
	"github.com/alireza0/x-ui/util/password"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// current is replaced when a backup is restored, while others are reading
var current atomic.Pointer[gorm.DB]

func initUser() error {
	db := GetDB()
	err := db.AutoMigrate(&model.User{})
	if err != nil {
		return err
	}
	var count int64
	err = db.Model(&model.User{}).Count(&count).Error
	if err != nil {
		return err
	}
	if count == 0 {
		user := &model.User{
			Username: "admin",
			Password: "admin",
		}
		return db.Create(user).Error
	}
	return nil
}

// firstSettings are for a new panel only: subscriptions are on, under
// addresses nobody can guess. A panel from before keeps what it had.
func firstSettings() error {
	token := func() string {
		b := make([]byte, 9)
		_, _ = rand.Read(b)
		return "/" + hex.EncodeToString(b) + "/"
	}
	rows := []model.Setting{{Key: "subEnable", Value: "true"}, {Key: "subPath", Value: token()}, {Key: "subJsonPath", Value: token()}}
	if l, err := net.Listen("tcp", ":2096"); err == nil {
		l.Close()
	} else if l, err := net.Listen("tcp", ":0"); err == nil {
		rows = append(rows, model.Setting{Key: "subPort", Value: strconv.Itoa(l.Addr().(*net.TCPAddr).Port)})
		l.Close()
	}
	return GetDB().Create(&rows).Error
}

func InitDB(dbPath string) error {
	dir := path.Dir(dbPath)
	err := os.MkdirAll(dir, 0o700)
	if err != nil {
		return err
	}
	if err := onlyOurs(dir, dbPath); err != nil {
		return err
	}

	var gormLogger logger.Interface

	if config.IsDebug() {
		gormLogger = logger.Default
	} else {
		gormLogger = logger.Discard
	}

	c := &gorm.Config{
		Logger: gormLogger,
	}
	db, err := gorm.Open(sqlite.Open(dbPath), c)
	if err != nil {
		return err
	}
	current.Store(db)

	fresh := !db.Migrator().HasTable(&model.User{})
	err = initUser()
	if err != nil {
		return err
	}
	err = db.AutoMigrate(
		&model.Inbound{},
		&model.Outbound{},
		&model.RoutingRule{},
		&model.Setting{},
		&xray.ClientTraffic{},
		&model.Node{},
		&model.NodeInvite{},
		&model.Relay{},
		&model.TunnelPair{},
		&model.CtlLink{},
		&model.MirrorUsage{},
		&model.MirrorNote{},
		&model.MirrorReceipt{},
		&model.FormerName{},
		&model.EntryMeter{},
		&model.EntryTraffic{},
		&model.AdminSession{},
		&model.Person{},
		&model.PersonDevice{},
		&model.PersonIP{},
		&model.PersonDay{},
		&model.ReachMinute{},
		&model.ReachNet{},
		&model.ReachVisit{},
		&model.ReachEvent{},
	)
	if err == nil {
		// a removed server's name may be used again: uniqueness only among live servers
		err = db.Exec("DROP INDEX IF EXISTS idx_nodes_name").Error
	}
	if err == nil {
		err = db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS ux_nodes_live_name ON nodes(name) WHERE status <> 'revoked'").Error
	}
	if err == nil {
		// routes from before private links keep working exactly as they did
		err = db.Exec("UPDATE relays SET mode = 'direct' WHERE mode IS NULL OR mode = ''").Error
	}
	if err == nil && fresh {
		err = firstSettings()
	}
	if err != nil {
		return err
	}

	if err := migrations.Run(db); err != nil {
		return err
	}
	return hashPasswords()
}

// onlyOurs keeps the other users of this server away from the database: every
// key is in it. SQLite gives its journal the same permissions.
func onlyOurs(dir, dbPath string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	if dir == "/etc/shabah" { // any other folder may hold more than ours
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chmod(dbPath, 0o600)
}

// hashPasswords replaces passwords that are still kept as they are: from before
// 1.26.1, or in a backup from then. It runs with every start for that reason.
func hashPasswords() error {
	var users []model.User
	db := GetDB()
	if err := db.Find(&users).Error; err != nil {
		return err
	}
	for _, u := range users {
		if u.Password == "" || password.Hashed(u.Password) {
			continue
		}
		h, err := password.Hash(u.Password)
		if err != nil {
			return err
		}
		if err := db.Model(&model.User{}).Where("id = ? AND password = ?", u.Id, u.Password).Update("password", h).Error; err != nil {
			return err
		}
	}
	return nil
}

// Copy writes a complete copy of the database, also while it is in use. The
// logins of this moment are nothing for a backup and stay out.
func Copy(to string) error {
	if err := GetDB().Exec("VACUUM INTO ?", to).Error; err != nil {
		return err
	}
	if err := os.Chmod(to, 0o600); err != nil {
		return err
	}
	c, err := gorm.Open(sqlite.Open(to), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		return err
	}
	raw, err := c.DB()
	if err != nil {
		return err
	}
	defer raw.Close()
	return c.Connection(func(tx *gorm.DB) error {
		if err := tx.Exec("PRAGMA secure_delete = ON").Error; err != nil {
			return err
		}
		return tx.Exec("DELETE FROM admin_sessions").Error
	})
}

// ValidatePanelDB refuses a file that is no panel's: without a login in it, the
// panel would come up with the default one.
func ValidatePanelDB(dbPath string) error {
	if err := ValidateSQLiteDB(dbPath); err != nil {
		return err
	}
	c, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		return err
	}
	raw, err := c.DB()
	if err != nil {
		return err
	}
	defer raw.Close()
	for _, t := range []string{"users", "inbounds", "settings"} {
		if !c.Migrator().HasTable(t) {
			return common.NewError("this is not the database of a panel")
		}
	}
	var n int64
	if err := c.Table("users").Where("username <> '' AND password <> ''").Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		return common.NewError("there is no login in this database")
	}
	return nil
}

func CloseDB() error {
	if db := GetDB(); db != nil {
		sqlDB, err := db.DB()
		if err != nil {
			return err
		}
		return sqlDB.Close()
	}
	return nil
}

func GetDB() *gorm.DB {
	return current.Load()
}

func IsNotFound(err error) bool {
	return err == gorm.ErrRecordNotFound
}

func IsSQLiteDB(file io.Reader) (bool, error) {
	signature := []byte("SQLite format 3\x00")
	buf := make([]byte, len(signature))
	_, err := file.Read(buf)
	if err != nil {
		return false, err
	}
	return bytes.Equal(buf, signature), nil
}

func ValidateSQLiteDB(dbPath string) error {
	if _, err := os.Stat(dbPath); err != nil { // file must exist
		return err
	}
	gdb, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		return err
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		return err
	}
	defer sqlDB.Close()
	var res string
	if err := gdb.Raw("PRAGMA integrity_check;").Scan(&res).Error; err != nil {
		return err
	}
	if res != "ok" {
		return common.NewError("sqlite integrity check failed: " + res)
	}
	return nil
}
