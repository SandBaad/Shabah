package database

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"strconv"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database/migrations"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/util/common"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var db *gorm.DB

func initUser() error {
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
	return db.Create(&rows).Error
}

func InitDB(dbPath string) error {
	dir := path.Dir(dbPath)
	err := os.MkdirAll(dir, fs.ModeDir)
	if err != nil {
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
	db, err = gorm.Open(sqlite.Open(dbPath), c)
	if err != nil {
		return err
	}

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
		&model.FormerName{},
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

	return migrations.Run(db)
}

func CloseDB() error {
	if db != nil {
		sqlDB, err := db.DB()
		if err != nil {
			return err
		}
		return sqlDB.Close()
	}
	return nil
}

func GetDB() *gorm.DB {
	return db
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

func Checkpoint() error {
	// Update WAL
	err := db.Exec("PRAGMA wal_checkpoint;").Error
	if err != nil {
		return err
	}
	return nil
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
