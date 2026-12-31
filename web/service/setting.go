package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/common"
	"github.com/alireza0/x-ui/util/random"
	"github.com/alireza0/x-ui/util/reflect_util"
	"github.com/alireza0/x-ui/web/entity"
	"github.com/alireza0/x-ui/web/session"

	"gorm.io/gorm"
)

var defaultValueMap = map[string]string{
	"xrayTemplateConfig":    config.GetDefaultXrayTemplate(),
	"webListen":             "",
	"webDomain":             "",
	"webPort":               "54321",
	"webCertFile":           "",
	"webKeyFile":            "",
	"secret":                random.Seq(32),
	"webBasePath":           "/",
	"sessionMaxAge":         "0",
	"pageSize":              "0",
	"expireDiff":            "0",
	"trafficDiff":           "0",
	"remarkModel":           "-ieo",
	"outboundTestUrl":       "https://www.gstatic.com/generate_204",
	"timeLocation":          "Asia/Tehran",
	"tgBotEnable":           "false",
	"tgBotToken":            "",
	"tgBotChatId":           "",
	"tgBotProxy":            "",
	"tgBotNotifyOnly":       "false",
	"tgRunTime":             "@daily",
	"tgBotBackup":           "false",
	"tgBotLoginNotify":      "false",
	"tgCpu":                 "0",
	"tgLang":                "en-US",
	"subEnable":             "false",
	"subListen":             "",
	"subPort":               "2096",
	"subPath":               "/sub/",
	"subDomain":             "",
	"subCertFile":           "",
	"subKeyFile":            "",
	"subUpdates":            "12",
	"subEncrypt":            "true",
	"subShowInfo":           "false",
	"subURI":                "",
	"subJsonPath":           "/json/",
	"subJsonURI":            "",
	"subJsonMux":            "",
	"subJsonRules":          "",
	"subPage":               "true",
	"subViaRelay":           "0",
	"adBlock":               "false",
	"adBlockAll":            "false",
	"adultBlock":            "false",
	"adultBlockAll":         "false",
	"listsAuto":             "false",
	"listsAsked":            "0",
	"listLinks":             "",
	"nodeOwn":               "",
	"smartTunnel":           "true",
	"nodeMirror":            "",
	"mirrorHash":            "",
	"mirrorSent":            "",
	"mirrorSeq":             "0",
	"twoFactorLastStep":     "0",
	"mirrorHosts":           "",
	"serve":                 "",
	"mainAddress":           "",
	"handover":              "",
	"goneAddress":           "",
	"usageSplit":            "",
	"mirrorGrants":          "",
	"mirrorSetupWoke":       "",
	"smtpEnable":            "false",
	"smtpHost":              "",
	"smtpPort":              "587",
	"smtpUser":              "",
	"smtpPass":              "",
	"smtpFrom":              "",
	"smtpName":              "",
	"smtpTo":                "",
	"smtpSecurity":          "starttls",
	"smtpEvents":            "loginFail,xrayDown,nodeDown",
	"tgEvents":              "",
	"notifyCpu":             "90",
	"notifyMemory":          "90",
	"reachEnable":           "true",
	"reachLearn":            "false",
	"subTitle":              "",
	"subSupport":            "",
	"subAnnounce":           "",
	"globalReset":           "",
	"globalResetLast":       "0",
	"warp":                  "",
	"ipBlockAfterRemove":    "false",
	"twoFactorEnable":       "false",
	"twoFactorSecret":       "",
	"twoFactorBackup":       "[]",
	"twoFactorEnabledAt":    "0",
	"loginGuardEnable":      "true",
	"loginGuardMaxAttempts": "5",
	"loginGuardLockMinutes": "15",
	"passkeys":              "[]",
	"passkeyUserHandle":     "",
	"loginStyle":            "passkey-first",
	"clusterEnable":         "false",
	"clusterPort":           "0",
	"xrayApiPort":           "0",
	"clusterListen":         "",
	"netCoreTarget":         "",
	"netAttempt":            "0",
	"netFollowAlways":       "false",
	"netFollowAnswer":       "",
	"updateChannel":         "stable",
	"tunnelPool":            "",
	"tunnelEndpoint":        "",
	"firewallManaged":       "",
	"firewallClosed":        "",
	"clusterHost":           "",
	"clusterId":             "",
	"clusterCAKey":          "",
	"clusterCACert":         "",
	"clusterTLSKey":         "",
	"clusterTLSCert":        "",
	"nodeSelfName":          "",
	"nodeSelfRole":          "exit",
}

type SettingService struct{}

func (s *SettingService) GetAllSetting() (*entity.AllSetting, error) {
	db := database.GetDB()
	settings := make([]*model.Setting, 0)
	err := db.Model(model.Setting{}).Not("key = ?", "xrayTemplateConfig").Find(&settings).Error
	if err != nil {
		return nil, err
	}
	allSetting := &entity.AllSetting{}
	t := reflect.TypeOf(allSetting).Elem()
	v := reflect.ValueOf(allSetting).Elem()
	fields := reflect_util.GetFields(t)

	setSetting := func(key, value string) (err error) {
		defer func() {
			panicErr := recover()
			if panicErr != nil {
				err = errors.New(fmt.Sprint(panicErr))
			}
		}()

		var found bool
		var field reflect.StructField
		for _, f := range fields {
			if f.Tag.Get("json") == key {
				field = f
				found = true
				break
			}
		}

		if !found {
			// Some settings are automatically generated, no need to return to the front end to modify the user
			return nil
		}

		fieldV := v.FieldByName(field.Name)
		switch t := fieldV.Interface().(type) {
		case int:
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return err
			}
			fieldV.SetInt(n)
		case string:
			fieldV.SetString(value)
		case bool:
			fieldV.SetBool(value == "true")
		default:
			return common.NewErrorf("unknown field %v type %v", key, t)
		}
		return
	}

	keyMap := map[string]bool{}
	for _, setting := range settings {
		err := setSetting(setting.Key, setting.Value)
		if err != nil {
			return nil, err
		}
		keyMap[setting.Key] = true
	}

	for key, value := range defaultValueMap {
		if keyMap[key] {
			continue
		}
		err := setSetting(key, value)
		if err != nil {
			return nil, err
		}
	}

	return allSetting, nil
}

func (s *SettingService) ResetSettings() error {
	return writeTx(func(tx *gorm.DB) error {
		// two-step login goes with the settings, and every session with it
		return errors.Join(tx.Where("1 = 1").Delete(model.Setting{}).Error, session.EndAll(tx))
	})
}

func (s *SettingService) getSetting(key string) (*model.Setting, error) {
	db := database.GetDB()
	setting := &model.Setting{}
	err := db.Model(model.Setting{}).Where("key = ?", key).First(setting).Error
	if err != nil {
		return nil, err
	}
	return setting, nil
}

func (s *SettingService) saveSetting(key string, value string) error {
	setting, err := s.getSetting(key)
	db := database.GetDB()
	if database.IsNotFound(err) {
		return db.Create(&model.Setting{
			Key:   key,
			Value: value,
		}).Error
	} else if err != nil {
		return err
	}
	setting.Key = key
	setting.Value = value
	return db.Save(setting).Error
}

func (s *SettingService) getString(key string) (string, error) {
	setting, err := s.getSetting(key)
	if database.IsNotFound(err) {
		value, ok := defaultValueMap[key]
		if !ok {
			return "", common.NewErrorf("key <%v> not in defaultValueMap", key)
		}
		return value, nil
	} else if err != nil {
		return "", err
	}
	return setting.Value, nil
}

func (s *SettingService) setString(key string, value string) error {
	return s.saveSetting(key, value)
}

func (s *SettingService) getBool(key string) (bool, error) {
	str, err := s.getString(key)
	if err != nil {
		return false, err
	}
	return strconv.ParseBool(str)
}

func (s *SettingService) setBool(key string, value bool) error {
	return s.setString(key, strconv.FormatBool(value))
}

func (s *SettingService) getInt64(key string) (int64, error) {
	str, err := s.getString(key)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(str, 10, 64)
}

func (s *SettingService) setInt64(key string, value int64) error {
	return s.setString(key, strconv.FormatInt(value, 10))
}

func (s *SettingService) getInt(key string) (int, error) {
	str, err := s.getString(key)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(str)
}

func (s *SettingService) setInt(key string, value int) error {
	return s.setString(key, strconv.Itoa(value))
}

func (s *SettingService) GetXrayConfigTemplate() (string, error) {
	return s.getString("xrayTemplateConfig")
}

// SetListen sets the address the web panel listens on ("" = every address).
func (s *SettingService) SetListen(listen string) error {
	return s.setString("webListen", listen)
}

func (s *SettingService) GetListen() (string, error) {
	return s.getString("webListen")
}

func (s *SettingService) GetWebDomain() (string, error) {
	return s.getString("webDomain")
}

func (s *SettingService) GetTgBotToken() (string, error) {
	return s.getString("tgBotToken")
}

func (s *SettingService) SetTgBotToken(token string) error {
	return s.setString("tgBotToken", token)
}

func (s *SettingService) GetTgBotChatId() (string, error) {
	return s.getString("tgBotChatId")
}

func (s *SettingService) SetTgBotChatId(chatIds string) error {
	return s.setString("tgBotChatId", chatIds)
}

// GetGlobalReset returns the cron schedule on which every client's traffic is
// reset, or an empty string when the feature is off.
func (s *SettingService) GetGlobalReset() (string, error) {
	return s.getString("globalReset")
}

func (s *SettingService) SetGlobalReset(spec string) error {
	return s.setString("globalReset", spec)
}

// GetGlobalResetLast returns the next boundary the reset job is waiting for.
func (s *SettingService) GetGlobalResetLast() (int64, error) {
	return s.getInt64("globalResetLast")
}

func (s *SettingService) SetGlobalResetLast(at int64) error {
	return s.setInt64("globalResetLast", at)
}

func (s *SettingService) GetTgBotProxy() (string, error) {
	return s.getString("tgBotProxy")
}

func (s *SettingService) SetTgBotProxy(proxyURL string) error {
	return s.setString("tgBotProxy", proxyURL)
}

func (s *SettingService) GetTgBotNotifyOnly() (bool, error) {
	return s.getBool("tgBotNotifyOnly")
}

func (s *SettingService) GetTgbotenabled() (bool, error) {
	return s.getBool("tgBotEnable")
}

func (s *SettingService) SetTgbotenabled(value bool) error {
	return s.setBool("tgBotEnable", value)
}

func (s *SettingService) GetTgbotRuntime() (string, error) {
	return s.getString("tgRunTime")
}

func (s *SettingService) SetTgbotRuntime(time string) error {
	return s.setString("tgRunTime", time)
}

func (s *SettingService) GetTgBotBackup() (bool, error) {
	return s.getBool("tgBotBackup")
}

func (s *SettingService) GetTgBotLoginNotify() (bool, error) {
	return s.getBool("tgBotLoginNotify")
}

func (s *SettingService) GetTgCpu() (int, error) {
	return s.getInt("tgCpu")
}

func (s *SettingService) GetTgLang() (string, error) {
	return s.getString("tgLang")
}

func (s *SettingService) GetPort() (int, error) {
	return s.getInt("webPort")
}

func (s *SettingService) SetPort(port int) error {
	return s.setInt("webPort", port)
}

func (s *SettingService) SetCertFile(webCertFile string) error {
	return s.setString("webCertFile", webCertFile)
}

func (s *SettingService) GetCertFile() (string, error) {
	return s.getString("webCertFile")
}

func (s *SettingService) SetKeyFile(webKeyFile string) error {
	return s.setString("webKeyFile", webKeyFile)
}

func (s *SettingService) GetKeyFile() (string, error) {
	return s.getString("webKeyFile")
}

func (s *SettingService) GetExpireDiff() (int, error) {
	return s.getInt("expireDiff")
}

func (s *SettingService) GetTrafficDiff() (int, error) {
	return s.getInt("trafficDiff")
}

func (s *SettingService) GetSessionMaxAge() (int, error) {
	return s.getInt("sessionMaxAge")
}

func (s *SettingService) GetRemarkModel() (string, error) {
	return s.getString("remarkModel")
}

func (s *SettingService) GetOutboundTestUrl() (string, error) {
	return s.getString("outboundTestUrl")
}

func (s *SettingService) GetSecret() ([]byte, error) {
	secret, err := s.getString("secret")
	if secret == defaultValueMap["secret"] {
		err := s.saveSetting("secret", secret)
		if err != nil {
			logger.Warning("save secret failed:", err)
		}
	}
	return []byte(secret), err
}

func (s *SettingService) SetBasePath(basePath string) error {
	if !strings.HasPrefix(basePath, "/") {
		basePath = "/" + basePath
	}
	if !strings.HasSuffix(basePath, "/") {
		basePath += "/"
	}
	return s.setString("webBasePath", basePath)
}

func (s *SettingService) GetBasePath() (string, error) {
	basePath, err := s.getString("webBasePath")
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(basePath, "/") {
		basePath = "/" + basePath
	}
	if !strings.HasSuffix(basePath, "/") {
		basePath += "/"
	}
	return basePath, nil
}

func (s *SettingService) GetTimeLocation() (*time.Location, error) {
	l, err := s.getString("timeLocation")
	if err != nil {
		return nil, err
	}
	location, err := time.LoadLocation(l)
	if err != nil {
		defaultLocation := defaultValueMap["timeLocation"]
		logger.Errorf("location <%v> not exist, using default location: %v", l, defaultLocation)
		location, err = time.LoadLocation(defaultLocation)
		if err != nil {
			logger.Errorf("failed to load default location, using UTC: %v", err)
			return time.UTC, nil
		}
		return location, nil
	}
	return location, nil
}

func (s *SettingService) GetSubEnable() (bool, error) {
	return s.getBool("subEnable")
}

func (s *SettingService) GetIpBlockAfterRemove() (bool, error) {
	return s.getBool("ipBlockAfterRemove")
}

func (s *SettingService) SetIpBlockAfterRemove(value bool) error {
	return s.setBool("ipBlockAfterRemove", value)
}

func (s *SettingService) GetSubListen() (string, error) {
	return s.getString("subListen")
}

func (s *SettingService) GetSubPort() (int, error) {
	return s.getInt("subPort")
}

func (s *SettingService) GetSubPath() (string, error) {
	return s.getString("subPath")
}

func (s *SettingService) GetSubJsonPath() (string, error) {
	return s.getString("subJsonPath")
}

func (s *SettingService) GetSubDomain() (string, error) {
	return s.getString("subDomain")
}

func (s *SettingService) GetSubCertFile() (string, error) {
	return s.getString("subCertFile")
}

func (s *SettingService) GetSubKeyFile() (string, error) {
	return s.getString("subKeyFile")
}

func (s *SettingService) GetSubUpdates() (string, error) {
	return s.getString("subUpdates")
}

func (s *SettingService) GetSubEncrypt() (bool, error) {
	return s.getBool("subEncrypt")
}

func (s *SettingService) GetSubShowInfo() (bool, error) {
	return s.getBool("subShowInfo")
}

func (s *SettingService) GetPageSize() (int, error) {
	return s.getInt("pageSize")
}

func (s *SettingService) GetSubURI() (string, error) {
	return s.getString("subURI")
}

func (s *SettingService) GetSubJsonURI() (string, error) {
	return s.getString("subJsonURI")
}

func (s *SettingService) GetSubJsonMux() (string, error) {
	return s.getString("subJsonMux")
}

func (s *SettingService) GetSubJsonRules() (string, error) {
	return s.getString("subJsonRules")
}

func (s *SettingService) GetWarp() (string, error) {
	return s.getString("warp")
}

func (s *SettingService) SetWarp(data string) error {
	return s.setString("warp", data)
}

func (s *SettingService) UpdateAllSetting(allSetting *entity.AllSetting) error {
	if err := allSetting.CheckValid(); err != nil {
		return err
	}

	return writeTx(func(tx *gorm.DB) error {
		// The reset job waits for the boundary it recorded last time. Switching to a
		// different schedule must not be held up by the old schedule's boundary, so
		// forget it and let the new schedule pick the next one.
		if previous, err := s.GetGlobalReset(); err == nil && previous != allSetting.GlobalReset {
			if err := saveSettingTx(tx, "globalResetLast", "0"); err != nil {
				return err
			}
		}
		v := reflect.ValueOf(allSetting).Elem()
		for _, field := range reflect_util.GetFields(v.Type()) {
			if err := saveSettingTx(tx, field.Tag.Get("json"), fmt.Sprint(v.FieldByName(field.Name).Interface())); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *SettingService) GetDefaultXrayConfig() (interface{}, error) {
	var jsonData interface{}
	err := json.Unmarshal([]byte(config.GetDefaultXrayTemplate()), &jsonData)
	if err != nil {
		return nil, err
	}
	return jsonData, nil
}

func (s *SettingService) GetDefaultSettings(host string) (interface{}, error) {
	type settingFunc func() (interface{}, error)
	settings := map[string]settingFunc{
		"expireDiff":         func() (interface{}, error) { return s.GetExpireDiff() },
		"trafficDiff":        func() (interface{}, error) { return s.GetTrafficDiff() },
		"pageSize":           func() (interface{}, error) { return s.GetPageSize() },
		"defaultCert":        func() (interface{}, error) { return s.GetCertFile() },
		"defaultKey":         func() (interface{}, error) { return s.GetKeyFile() },
		"tgBotEnable":        func() (interface{}, error) { return s.GetTgbotenabled() },
		"subEnable":          func() (interface{}, error) { return s.GetSubEnable() },
		"subPage":            func() (interface{}, error) { return s.getBool("subPage") },
		"subURI":             func() (interface{}, error) { return s.GetSubURI() },
		"subJsonURI":         func() (interface{}, error) { return s.GetSubJsonURI() },
		"remarkModel":        func() (interface{}, error) { return s.GetRemarkModel() },
		"ipBlockAfterRemove": func() (interface{}, error) { return s.GetIpBlockAfterRemove() },
	}

	result := make(map[string]interface{})

	for key, fn := range settings {
		value, err := fn()
		if err != nil {
			return "", err
		}
		result[key] = value
	}

	if result["subEnable"].(bool) && (result["subURI"].(string) == "" || result["subJsonURI"].(string) == "") {
		subURI := ""
		subPort, _ := s.GetSubPort()
		subPath, _ := s.GetSubPath()
		subJsonPath, _ := s.GetSubJsonPath()
		subDomain, _ := s.GetSubDomain()
		subKeyFile, _ := s.GetSubKeyFile()
		subCertFile, _ := s.GetSubCertFile()
		subTLS := false
		if subKeyFile != "" && subCertFile != "" {
			subTLS = true
		}
		if subDomain == "" {
			subDomain = strings.Split(host, ":")[0]
		}
		if subTLS {
			subURI = "https://"
		} else {
			subURI = "http://"
		}
		if (subPort == 443 && subTLS) || (subPort == 80 && !subTLS) {
			subURI += subDomain
		} else {
			subURI += fmt.Sprintf("%s:%d", subDomain, subPort)
		}
		if result["subURI"].(string) == "" {
			result["subURI"] = subURI + subPath
		}
		if result["subJsonURI"].(string) == "" {
			result["subJsonURI"] = subURI + subJsonPath
		}
	}

	return result, nil
}

// SetSubPort changes the subscription server port.
func (s *SettingService) SetSubPort(port int) error {
	return s.setInt("subPort", port)
}

func (s *SettingService) GetSubPage() (bool, error)       { return s.getBool("subPage") }
func (s *SettingService) GetSubTitle() (string, error)    { return s.getString("subTitle") }
func (s *SettingService) GetSubSupport() (string, error)  { return s.getString("subSupport") }
func (s *SettingService) GetSubAnnounce() (string, error) { return s.getString("subAnnounce") }

// publicSubPort is the port subscriptions are served on, or 0 when they are off
// or only for a proxy on this server.
func (s *SettingService) publicSubPort() int {
	if on, err := s.GetSubEnable(); err != nil || !on || Slim() {
		return 0
	}
	listen, _ := s.GetSubListen()
	if ip := net.ParseIP(strings.TrimSpace(listen)); ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
		return 0
	}
	p, _ := s.GetSubPort()
	return p
}

// SubFingerprint changes when the subscription server has to start again.
func (s *SettingService) SubFingerprint() string {
	out := ""
	for _, k := range []string{"subEnable", "subListen", "subPort", "subPath", "subJsonPath", "subDomain", "subCertFile", "subKeyFile", "subUpdates", "subEncrypt", "subShowInfo", "subJsonMux", "subJsonRules", "remarkModel", "subPage", "subTitle", "subSupport", "subAnnounce", "subURI"} {
		v, _ := s.getString(k)
		out += k + "=" + v + "\n"
	}
	return out
}

// FirewallManaged reports whether the owner let Shabah manage ufw rules on
// this server. It does from the start: an inbound whose port stays closed is of
// no use. Only what is closed at that moment, on a panel that already has
// inbounds, is left alone until its owner opens it.
func (s *SettingService) FirewallManaged() bool {
	v, _ := s.getString("firewallManaged")
	switch v {
	case "true":
		return true
	case "false":
		return false
	}
	if ufwActive() && !ufwHasShabahRules() && hasInbounds() {
		_ = s.setFirewallClosed((&FirewallService{}).closedNow())
	}
	_ = s.setString("firewallManaged", "true")
	return true
}

// firewallClosed lists what Shabah leaves closed, see FirewallService.leaveClosed.
func (s *SettingService) firewallClosed() []string {
	v, _ := s.getString("firewallClosed")
	return strings.FieldsFunc(v, func(r rune) bool { return r == ',' })
}

func (s *SettingService) setFirewallClosed(specs []string) error {
	return s.setString("firewallClosed", strings.Join(specs, ","))
}

// SetFirewallManaged turns automatic ufw rule management on or off.
func (s *SettingService) SetFirewallManaged(on bool) error {
	if err := s.setFirewallClosed(nil); err != nil {
		return err
	}
	return s.setString("firewallManaged", strconv.FormatBool(on))
}

// XrayAPIPort returns this install's private Xray API port. The upstream
// default (62789) is shared by every x-ui flavour, so two panels on one
// server would fight over it; each Shabah install picks its own once.
func (s *SettingService) XrayAPIPort() int {
	if p, _ := s.getInt("xrayApiPort"); p > 0 {
		return p
	}
	p := pickFreeLocalPort(20000, 40000)
	_ = s.setInt("xrayApiPort", p)
	return p
}

// SetPlain stores a plain string setting (used by the command line).
func (s *SettingService) SetPlain(key, value string) error {
	return s.setString(key, value)
}

// hasInbounds reports whether there is an inbound at all.
func hasInbounds() bool {
	var n int64
	return database.GetDB().Model(&model.Inbound{}).Count(&n).Error == nil && n > 0
}
