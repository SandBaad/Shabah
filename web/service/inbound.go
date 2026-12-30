package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/common"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type InboundService struct {
	xrayApi xray.XrayAPI
	tx      *gorm.DB       // inside of write
	after   *[]func() bool // what the core hears once it is saved
}

const (
	safeBatchSize = 500
)

func (s *InboundService) GetInbounds(userId int) ([]*model.Inbound, error) {
	db := s.conn()
	var inbounds []*model.Inbound
	err := db.Model(model.Inbound{}).Preload("ClientStats").Where("user_id = ?", userId).Find(&inbounds).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return nil, err
	}
	return inbounds, nil
}

func (s *InboundService) GetAllInbounds() ([]*model.Inbound, error) {
	db := s.conn()
	var inbounds []*model.Inbound
	err := db.Model(model.Inbound{}).Preload("ClientStats").Find(&inbounds).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return nil, err
	}
	return inbounds, nil
}

// checkPortExist reports whether another inbound listening on the same
// address takes any of this inbound's ports, its extra ports and ranges
// included.
func (s *InboundService) checkPortExist(inbound *model.Inbound, ignoreId int) (bool, error) {
	ports, err := inboundPorts(inbound)
	if err != nil {
		return false, err
	}
	// the server network port belongs to Shabah itself
	if cs := (&ClusterService{}); cs.Enabled() {
		if cp := cs.Port(); cp > 0 {
			for _, r := range ports {
				if r[0] <= cp && cp <= r[1] {
					return true, nil
				}
			}
		}
	}
	db := s.conn().Model(model.Inbound{})
	if listen := inbound.Listen; !(listen == "" || listen == "0.0.0.0" || listen == "::" || listen == "::0") {
		db = db.Where("listen IN ?", []string{listen, "", "0.0.0.0", "::", "::0"})
	}
	if ignoreId > 0 {
		db = db.Where("id != ?", ignoreId)
	}
	var others []*model.Inbound
	if err := db.Find(&others).Error; err != nil {
		return false, err
	}
	for _, other := range others {
		taken, err := inboundPorts(other)
		if err != nil {
			continue
		}
		for _, r := range ports {
			for _, o := range taken {
				if r[0] <= o[1] && o[0] <= r[1] {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// inboundPorts reads an inbound's port and extra ports as ranges.
func inboundPorts(inbound *model.Inbound) ([][2]int, error) {
	ranges := [][2]int{{inbound.Port, inbound.Port}}
	for _, part := range strings.Split(inbound.ExtraPorts, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		from, to, found := strings.Cut(part, "-")
		start, err1 := strconv.Atoi(strings.TrimSpace(from))
		end := start
		var err2 error
		if found {
			end, err2 = strconv.Atoi(strings.TrimSpace(to))
		}
		if err1 != nil || err2 != nil || start < 1 || end > 65535 || start > end {
			return nil, common.NewErrorf("invalid extra ports %q", part)
		}
		ranges = append(ranges, [2]int{start, end})
	}
	return ranges, nil
}

func (s *InboundService) GetClients(inbound *model.Inbound) ([]model.Client, error) {
	settings := map[string][]model.Client{}
	json.Unmarshal([]byte(inbound.Settings), &settings)
	if settings == nil {
		return nil, fmt.Errorf("setting is null")
	}

	clients := settings["clients"]
	if clients == nil {
		return nil, nil
	}
	return clients, nil
}

func (s *InboundService) getAllEmails() ([]string, error) {
	db := s.conn()
	var emails []string
	err := db.Raw(`
		SELECT JSON_EXTRACT(client.value, '$.email')
		FROM inbounds,
			JSON_EACH(JSON_EXTRACT(inbounds.settings, '$.clients')) AS client
		`).Scan(&emails).Error
	if err != nil {
		return nil, err
	}
	return emails, nil
}

func (s *InboundService) contains(slice []string, str string) bool {
	lowerStr := strings.ToLower(str)
	for _, s := range slice {
		if strings.ToLower(s) == lowerStr {
			return true
		}
	}
	return false
}

func (s *InboundService) checkEmailsExistForClients(clients []model.Client) (string, error) {
	allEmails, err := s.getAllEmails()
	if err != nil {
		return "", err
	}
	var emails []string
	for _, client := range clients {
		if client.Email != "" {
			if s.contains(emails, client.Email) {
				return client.Email, nil
			}
			if s.contains(allEmails, client.Email) {
				return client.Email, nil
			}
			emails = append(emails, client.Email)
		}
	}
	return "", nil
}

func (s *InboundService) checkEmailExistForInbound(inbound *model.Inbound) (string, error) {
	clients, err := s.GetClients(inbound)
	if err != nil {
		return "", err
	}
	allEmails, err := s.getAllEmails()
	if err != nil {
		return "", err
	}
	var emails []string
	for _, client := range clients {
		if client.Email != "" {
			if s.contains(emails, client.Email) {
				return client.Email, nil
			}
			if s.contains(allEmails, client.Email) {
				return client.Email, nil
			}
			emails = append(emails, client.Email)
		}
	}
	return "", nil
}

func (s *InboundService) AddInbound(inbound *model.Inbound) (*model.Inbound, bool, error) {
	exist, err := s.checkPortExist(inbound, 0)
	if err != nil {
		return inbound, false, err
	}
	if exist {
		return inbound, false, common.NewError("Port already exists:", inbound.Port)
	}

	existEmail, err := s.checkEmailExistForInbound(inbound)
	if err != nil {
		return inbound, false, err
	}
	if existEmail != "" {
		return inbound, false, common.NewError("Duplicate email:", existEmail)
	}
	if err = xray.CheckShadowsocks2022Keys(string(inbound.Protocol), inbound.Settings); err != nil {
		return inbound, false, err
	}
	if err = xray.CheckXDriveInbound(string(inbound.Protocol), inbound.Settings, inbound.StreamSettings); err != nil {
		return inbound, false, err
	}
	// an import or the API can bring masks or placements the core refuses,
	// and the running core gets this stream as it is saved
	inbound.StreamSettings = xray.NormalizeStreamJSON(inbound.StreamSettings)
	if err = checkInboundForCore(inbound); err != nil {
		return inbound, false, err
	}

	clients, err := s.GetClients(inbound)
	if err != nil {
		return inbound, false, err
	}

	// Secure client ID
	for _, client := range clients {
		switch inbound.Protocol {
		case "trojan":
			if client.Password == "" {
				return inbound, false, common.NewError("empty client ID")
			}
		case "shadowsocks":
			if client.Email == "" {
				return inbound, false, common.NewError("empty client ID")
			}
		case "hysteria":
			if client.Auth == "" {
				return inbound, false, common.NewError("empty client ID")
			}
		case "wireguard":
			if client.PublicKey == "" || client.Email == "" {
				return inbound, false, common.NewError("empty client ID")
			}
		case "masque":
			if client.Pass == "" || client.Email == "" {
				return inbound, false, common.NewError("empty client ID")
			}
		default:
			if client.ID == "" {
				return inbound, false, common.NewError("empty client ID")
			}
		}
	}

	needRestart, err := s.write(func(w *InboundService) error {
		if err := w.tx.Save(inbound).Error; err != nil {
			return err
		}
		if len(inbound.ClientStats) == 0 {
			for _, client := range clients {
				if err := w.newStat(inbound.Id, &client); err != nil {
					return err
				}
			}
		}
		w.later(func() (needRestart bool) {
			if inboundJson, include := liveInbound(inbound); inbound.Enable && include {
				s.xrayApi.Init(p.GetAPIAddr())
				err1 := s.xrayApi.AddInbound(inboundJson)
				if err1 == nil {
					logger.Debug("New inbound added by api:", inbound.Tag)
				} else {
					logger.Debug("Unable to add inbound by api:", err1)
					needRestart = true
				}
				s.xrayApi.Close()
			}
			s.syncIpLimitStore(ipLimitUpdatesFromClients(inbound, clients), nil)
			return needRestart
		})
		return nil
	})
	return inbound, needRestart, err
}

func (s *InboundService) DelInbound(id int) (bool, error) {
	inbound, err := s.GetInbound(id)
	if err != nil {
		return false, err
	}
	clients, err := s.GetClients(inbound)
	if err != nil {
		return false, err
	}
	removeEmails := make([]string, 0, len(clients))
	for _, client := range clients {
		if client.Email != "" {
			removeEmails = append(removeEmails, client.Email)
		}
	}

	return s.write(func(w *InboundService) error {
		if err := w.dropStats("inbound_id = ?", id); err != nil {
			return err
		}
		if err := w.tx.Delete(model.Inbound{}, id).Error; err != nil {
			return err
		}
		w.later(func() (needRestart bool) {
			if inbound.Enable {
				s.xrayApi.Init(p.GetAPIAddr())
				err1 := s.xrayApi.DelInbound(inbound.Tag)
				if err1 == nil {
					logger.Debug("Inbound deleted by api:", inbound.Tag)
				} else {
					logger.Debug("Unable to delete inbound by api:", err1)
					needRestart = true
				}
				s.xrayApi.Close()
			}
			s.syncIpLimitStore(nil, removeEmails)
			return needRestart
		})
		return nil
	})
}

func (s *InboundService) GetInbound(id int) (*model.Inbound, error) {
	db := s.conn()
	inbound := &model.Inbound{}
	err := db.Model(model.Inbound{}).First(inbound, id).Error
	if err != nil {
		return nil, err
	}
	return inbound, nil
}

func (s *InboundService) UpdateInbound(inbound *model.Inbound) (*model.Inbound, bool, error) {
	exist, err := s.checkPortExist(inbound, inbound.Id)
	if err != nil {
		return inbound, false, err
	}
	if exist {
		return inbound, false, common.NewError("Port already exists:", inbound.Port)
	}
	if err = xray.CheckShadowsocks2022Keys(string(inbound.Protocol), inbound.Settings); err != nil {
		return inbound, false, err
	}
	if err = xray.CheckXDriveInbound(string(inbound.Protocol), inbound.Settings, inbound.StreamSettings); err != nil {
		return inbound, false, err
	}
	// an import or the API can bring masks or placements the core refuses,
	// and the running core gets this stream as it is saved
	inbound.StreamSettings = xray.NormalizeStreamJSON(inbound.StreamSettings)
	if err = checkInboundForCore(inbound); err != nil {
		return inbound, false, err
	}

	oldInbound, err := s.GetInbound(inbound.Id)
	if err != nil {
		return inbound, false, err
	}

	oldClients, err := s.GetClients(oldInbound)
	if err != nil {
		return inbound, false, err
	}

	tag := oldInbound.Tag
	before := *oldInbound
	if err := s.conn().Where("inbound_id = ?", before.Id).Find(&before.ClientStats).Error; err != nil {
		return inbound, false, err
	}
	was, wasIn := liveInbound(&before)

	updated := *oldInbound
	needRestart, err := s.write(func(w *InboundService) error {
		if err := w.updateClientTraffics(w.tx, oldInbound, inbound); err != nil {
			return err
		}
		updated.Up = inbound.Up
		updated.Down = inbound.Down
		updated.Total = inbound.Total
		updated.Remark = inbound.Remark
		updated.Enable = inbound.Enable
		updated.ExpiryTime = inbound.ExpiryTime
		updated.Listen = inbound.Listen
		updated.Port = inbound.Port
		updated.ExtraPorts = inbound.ExtraPorts
		updated.Protocol = inbound.Protocol
		updated.Settings = inbound.Settings
		updated.StreamSettings = inbound.StreamSettings
		updated.Sniffing = inbound.Sniffing
		if inbound.Listen == "" || inbound.Listen == "0.0.0.0" || inbound.Listen == "::" || inbound.Listen == "::0" {
			updated.Tag = fmt.Sprintf("inbound-%v", inbound.Port)
		} else {
			updated.Tag = fmt.Sprintf("inbound-%v:%v", inbound.Listen, inbound.Port)
		}
		newClients, err := w.GetClients(&updated)
		if err != nil {
			return err
		}
		if err := w.tx.Save(&updated).Error; err != nil {
			return err
		}
		live := updated
		if err := w.tx.Where("inbound_id = ?", updated.Id).Find(&live.ClientStats).Error; err != nil {
			return err
		}
		w.later(func() (needRestart bool) {
			now, in := liveInbound(&live)
			if now != nil && in == wasIn && live.Enable == before.Enable && bytes.Equal(was, now) {
				// its name, or an address that is only for links: nothing for the core
				s.syncIpLimitStore(ipLimitUpdatesFromClients(&live, newClients), ipLimitRemovedEmails(oldClients, newClients))
				return false
			}
			s.xrayApi.Init(p.GetAPIAddr())
			if s.xrayApi.DelInbound(tag) == nil {
				logger.Debug("Old inbound deleted by api:", tag)
			}
			if inboundJson, include := now, in; live.Enable && include {
				if err2 := s.xrayApi.AddInbound(inboundJson); err2 == nil {
					logger.Debug("Updated inbound added by api:", live.Tag)
				} else {
					logger.Debug("Unable to update inbound by api:", err2)
					needRestart = true
				}
			}
			s.xrayApi.Close()
			s.syncIpLimitStore(ipLimitUpdatesFromClients(&live, newClients), ipLimitRemovedEmails(oldClients, newClients))
			return needRestart
		})
		return nil
	})
	return inbound, needRestart, err
}

func (s *InboundService) updateClientTraffics(tx *gorm.DB, oldInbound *model.Inbound, newInbound *model.Inbound) error {
	oldClients, err := s.GetClients(oldInbound)
	if err != nil {
		return err
	}
	newClients, err := s.GetClients(newInbound)
	if err != nil {
		return err
	}
	before, now := map[string]model.Client{}, map[string]bool{}
	for _, c := range oldClients {
		before[c.Email] = c
	}
	for _, c := range newClients {
		now[c.Email] = true
	}
	for _, c := range oldClients {
		if !now[c.Email] {
			if err := s.DelClientStat(tx, c.Email); err != nil {
				return err
			}
		}
	}
	terms := map[string]int64{}
	for _, c := range newClients {
		was, had := before[c.Email]
		if !had {
			if err := s.AddClientStat(tx, oldInbound.Id, &c); err != nil {
				return err
			}
			continue
		}
		if c.TotalGB == was.TotalGB && c.ExpiryTime == was.ExpiryTime && c.Reset == was.Reset && c.Enable == was.Enable {
			continue
		}
		var stat xray.ClientTraffic
		if err := tx.Where("email = ?", c.Email).Limit(1).Find(&stat).Error; err != nil {
			return err
		}
		// a form that was open while the term began or was renewed does not know:
		// taking its date would begin the term once more
		moment := time.Now().UnixMilli()
		if stat.ExpiryTime > 0 && c.ExpiryTime < 0 && was.ExpiryTime > 0 ||
			c.Reset > 0 && c.ExpiryTime > 0 && c.ExpiryTime <= moment && stat.ExpiryTime > moment {
			c.ExpiryTime = stat.ExpiryTime
			terms[c.Email] = stat.ExpiryTime
		}
		if err := s.UpdateClientStat(tx, c.Email, &c); err != nil {
			return err
		}
	}
	if len(terms) == 0 {
		return nil
	}
	set := map[string]any{}
	if err := json.Unmarshal([]byte(newInbound.Settings), &set); err != nil {
		return err
	}
	for _, c := range rawClients(set) {
		if at := terms[str(c, "email")]; at != 0 {
			c["expiryTime"] = at
		}
	}
	b, err := json.MarshalIndent(set, "", "  ")
	newInbound.Settings = string(b)
	return err
}

// xrayUserPayload builds the account fields the Xray API needs to add one client
// over gRPC. Only the fields belonging to the inbound's protocol are read on the
// other side, so it is safe to always fill in all of them. settings is the
// inbound's decoded settings, needed for the Shadowsocks cipher.
func xrayUserPayload(settings map[string]interface{}, client *model.Client) map[string]interface{} {
	cipher, _ := settings["method"].(string)
	flow := client.Flow
	// as in the config: the core knows only vision, udp443 is the panel's
	if flow == "xtls-rprx-vision-udp443" {
		flow = "xtls-rprx-vision"
	}
	payload := map[string]interface{}{
		"email":        client.Email,
		"id":           client.ID,
		"auth":         client.Auth,
		"pass":         client.Pass,
		"flow":         flow,
		"password":     client.Password,
		"cipher":       cipher,
		"publicKey":    client.PublicKey,
		"preSharedKey": client.PreSharedKey,
		"allowedIPs":   client.AllowedIPs,
		"keepAlive":    client.KeepAlive,
	}
	if client.Reverse != nil && client.Reverse.Tag != "" {
		reverse := map[string]interface{}{"tag": client.Reverse.Tag}
		if len(client.Reverse.Sniffing) > 0 {
			reverse["sniffing"] = client.Reverse.Sniffing
		}
		payload["reverse"] = reverse
	}
	return payload
}

func (s *InboundService) AddInboundClient(data *model.Inbound) (bool, error) {
	clients, err := s.GetClients(data)
	if err != nil {
		return false, err
	}

	var settings map[string]interface{}
	err = json.Unmarshal([]byte(data.Settings), &settings)
	if err != nil {
		return false, err
	}

	interfaceClients := settings["clients"].([]interface{})
	existEmail, err := s.checkEmailsExistForClients(clients)
	if err != nil {
		return false, err
	}
	if existEmail != "" {
		return false, common.NewError("Duplicate email:", existEmail)
	}

	oldInbound, err := s.GetInbound(data.Id)
	if err != nil {
		return false, err
	}

	// Secure client ID
	for _, client := range clients {
		switch oldInbound.Protocol {
		case "trojan":
			if client.Password == "" {
				return false, common.NewError("empty client ID")
			}
		case "shadowsocks":
			if client.Email == "" {
				return false, common.NewError("empty client ID")
			}
		case "hysteria":
			if client.Auth == "" {
				return false, common.NewError("empty client ID")
			}
		case "wireguard":
			if client.PublicKey == "" || client.Email == "" {
				return false, common.NewError("empty client ID")
			}
		case "masque":
			if client.Pass == "" || client.Email == "" {
				return false, common.NewError("empty client ID")
			}
		default:
			if client.ID == "" {
				return false, common.NewError("empty client ID")
			}
		}
	}

	var oldSettings map[string]interface{}
	err = json.Unmarshal([]byte(oldInbound.Settings), &oldSettings)
	if err != nil {
		return false, err
	}

	_, wasLive := liveInbound(oldInbound)
	oldClients, _ := oldSettings["clients"].([]interface{})
	oldClients = append(oldClients, interfaceClients...)

	oldSettings["clients"] = oldClients

	newSettings, err := json.MarshalIndent(oldSettings, "", "  ")
	if err != nil {
		return false, err
	}

	oldInbound.Settings = string(newSettings)
	if err = xray.CheckShadowsocks2022Keys(string(oldInbound.Protocol), oldInbound.Settings); err != nil {
		return false, err
	}
	if err = xray.CheckXDriveInbound(string(oldInbound.Protocol), oldInbound.Settings, oldInbound.StreamSettings); err != nil {
		return false, err
	}

	return s.write(func(w *InboundService) error {
		for _, client := range clients {
			if err := w.newStat(data.Id, &client); err != nil {
				return err
			}
		}
		if err := w.tx.Save(oldInbound).Error; err != nil {
			return err
		}
		w.later(func() (needRestart bool) {
			s.xrayApi.Init(p.GetAPIAddr())
			for _, client := range clients {
				if client.Email == "" {
					needRestart = true
				} else if client.Enable && wasLive && oldInbound.Enable {
					err1 := s.xrayApi.AddUser(string(oldInbound.Protocol), oldInbound.Tag, xrayUserPayload(oldSettings, &client))
					if err1 == nil {
						logger.Debug("Client added by api:", client.Email)
					} else {
						logger.Debug("Error in adding client by api:", err1)
						needRestart = true
					}
				}
			}
			// it was not running for lack of users: now it can
			if inboundJson, include := liveInbound(oldInbound); !wasLive && include && oldInbound.Enable {
				if err1 := s.xrayApi.AddInbound(inboundJson); err1 != nil {
					logger.Debug("Unable to add inbound by api:", err1)
					needRestart = true
				}
			}
			s.xrayApi.Close()
			s.syncIpLimitStore(ipLimitUpdatesFromClients(oldInbound, clients), nil)
			return needRestart
		})
		return nil
	})
}

func (s *InboundService) DelInboundClient(inboundId int, clientId string) (bool, error) {
	oldInbound, err := s.GetInbound(inboundId)
	if err != nil {
		logger.Error("Load Old Data Error")
		return false, err
	}
	var settings map[string]interface{}
	err = json.Unmarshal([]byte(oldInbound.Settings), &settings)
	if err != nil {
		return false, err
	}

	email := ""
	client_key := "id"
	switch oldInbound.Protocol {
	case "trojan":
		client_key = "password"
	case "shadowsocks":
		client_key = "email"
	case "hysteria":
		client_key = "auth"
	case "wireguard", "masque":
		client_key = "email"
	}

	interfaceClients, _ := settings["clients"].([]interface{})
	newClients := []interface{}{} // never null: the core reads that differently
	needApiDel := false
	for _, client := range interfaceClients {
		c := client.(map[string]interface{})
		c_id := c[client_key].(string)
		if c_id == clientId {
			email, _ = c["email"].(string)
			needApiDel, _ = c["enable"].(bool)
		} else {
			newClients = append(newClients, client)
		}
	}

	settings["clients"] = newClients
	newSettings, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return false, err
	}

	oldInbound.Settings = string(newSettings)

	return s.write(func(w *InboundService) error {
		notDepleted := true
		if email != "" {
			err := w.tx.Model(xray.ClientTraffic{}).Select("enable").Where("email = ?", email).First(&notDepleted).Error
			if err != nil && err != gorm.ErrRecordNotFound {
				logger.Error("Get stats error")
				return err
			}
			if err := w.DelClientStat(w.tx, email); err != nil {
				logger.Error("Delete stats Data Error")
				return err
			}
		}
		if err := w.tx.Save(oldInbound).Error; err != nil {
			return err
		}
		w.later(func() (needRestart bool) {
			s.xrayApi.Init(p.GetAPIAddr())
			defer s.xrayApi.Close()
			if email != "" && needApiDel && notDepleted {
				onlineIPs := s.collectClientOnlineIPs(email)
				err1 := s.xrayApi.RemoveUser(oldInbound.Tag, email)
				if err1 == nil {
					logger.Debug("Client deleted by api:", email)
					blockIPsForPort(onlineIPs, uint16(oldInbound.Port))
					needRestart = !cutOff(onlineIPs, portsOf(oldInbound))
				} else if strings.Contains(err1.Error(), fmt.Sprintf("User %s not found.", email)) {
					logger.Debug("User is already deleted. Nothing to do more...")
				} else {
					logger.Debug("Error in deleting client by api:", err1)
					needRestart = true
				}
			}
			// the last user is gone and the core would now let in anyone with the server key
			if _, include := liveInbound(oldInbound); !include && oldInbound.Enable {
				if err1 := s.xrayApi.DelInbound(oldInbound.Tag); err1 != nil {
					logger.Debug("Unable to stop an inbound without users:", err1)
				}
			}
			if email != "" {
				s.syncIpLimitStore(nil, []string{email})
			}
			return needRestart
		})
		return nil
	})
}

func (s *InboundService) UpdateInboundClient(data *model.Inbound, clientId string) (bool, error) {
	clients, err := s.GetClients(data)
	if err != nil {
		return false, err
	}

	var settings map[string]interface{}
	err = json.Unmarshal([]byte(data.Settings), &settings)
	if err != nil {
		return false, err
	}

	interfaceClients := settings["clients"].([]interface{})

	oldInbound, err := s.GetInbound(data.Id)
	if err != nil {
		return false, err
	}

	oldClients, err := s.GetClients(oldInbound)
	if err != nil {
		return false, err
	}

	oldEmail := ""
	newClientId := ""
	clientIndex := -1
	for index, oldClient := range oldClients {
		oldClientId := ""
		switch oldInbound.Protocol {
		case "trojan":
			oldClientId = oldClient.Password
			newClientId = clients[0].Password
		case "shadowsocks":
			oldClientId = oldClient.Email
			newClientId = clients[0].Email
		case "hysteria":
			oldClientId = oldClient.Auth
			newClientId = clients[0].Auth
		case "wireguard", "masque":
			oldClientId = oldClient.Email
			newClientId = clients[0].Email
		default:
			oldClientId = oldClient.ID
			newClientId = clients[0].ID
		}
		if clientId == oldClientId {
			oldEmail = oldClient.Email
			clientIndex = index
			break
		}
	}

	// Validate new client ID
	if newClientId == "" || clientIndex == -1 {
		return false, common.NewError("empty client ID")
	}

	if len(clients[0].Email) > 0 && clients[0].Email != oldEmail {
		existEmail, err := s.checkEmailsExistForClients(clients)
		if err != nil {
			return false, err
		}
		if existEmail != "" {
			return false, common.NewError("Duplicate email:", existEmail)
		}
	}

	var oldSettings map[string]interface{}
	err = json.Unmarshal([]byte(oldInbound.Settings), &oldSettings)
	if err != nil {
		return false, err
	}
	settingsClients := oldSettings["clients"].([]interface{})
	settingsClients[clientIndex] = interfaceClients[0]
	oldSettings["clients"] = settingsClients

	newSettings, err := json.MarshalIndent(oldSettings, "", "  ")
	if err != nil {
		return false, err
	}

	oldInbound.Settings = string(newSettings)
	if err = xray.CheckShadowsocks2022Keys(string(oldInbound.Protocol), oldInbound.Settings); err != nil {
		return false, err
	}
	if err = xray.CheckXDriveInbound(string(oldInbound.Protocol), oldInbound.Settings, oldInbound.StreamSettings); err != nil {
		return false, err
	}
	return s.write(func(w *InboundService) error {
		var err error
		switch {
		case clients[0].Email == "":
			err = w.DelClientStat(w.tx, oldEmail)
		case oldEmail != "":
			err = w.UpdateClientStat(w.tx, oldEmail, &clients[0])
		default:
			err = w.AddClientStat(w.tx, data.Id, &clients[0])
		}
		if err != nil {
			return err
		}
		if err := w.tx.Save(oldInbound).Error; err != nil {
			return err
		}
		w.later(func() (needRestart bool) {
			if len(oldEmail) > 0 {
				var onlineIPs []string
				s.xrayApi.Init(p.GetAPIAddr())
				if oldClients[clientIndex].Enable {
					if !clients[0].Enable || !sameSecrets(&oldClients[clientIndex], &clients[0]) {
						onlineIPs = s.collectClientOnlineIPs(oldEmail)
					}
					err1 := s.xrayApi.RemoveUser(oldInbound.Tag, oldEmail)
					if err1 == nil {
						logger.Debug("Old client deleted by api:", oldEmail)
						if !clients[0].Enable {
							blockIPsForPort(onlineIPs, uint16(oldInbound.Port))
						}
					} else {
						if strings.Contains(err1.Error(), fmt.Sprintf("User %s not found.", oldEmail)) {
							logger.Debug("User is already deleted. Nothing to do more...")
						} else {
							logger.Debug("Error in deleting client by api:", err1)
							needRestart = true
						}
					}
				}
				if clients[0].Enable {
					err1 := s.xrayApi.AddUser(string(oldInbound.Protocol), oldInbound.Tag, xrayUserPayload(oldSettings, &clients[0]))
					if err1 == nil {
						logger.Debug("Client edited by api:", clients[0].Email)
					} else {
						logger.Debug("Error in adding client by api:", err1)
						needRestart = true
					}
				}
				s.xrayApi.Close()
				if !cutOff(onlineIPs, portsOf(oldInbound)) {
					needRestart = true
				}
			} else {
				logger.Debug("Client old email not found")
				needRestart = true
			}
			removeEmails := []string{}
			if oldEmail != "" && oldEmail != clients[0].Email {
				removeEmails = append(removeEmails, oldEmail)
			}
			update := ipLimitUpdatesFromClients(oldInbound, []model.Client{clients[0]})
			update[0].ResetIPs = true
			s.syncIpLimitStore(update, removeEmails)
			return needRestart
		})
		return nil
	})
}

// AddTraffic counts what the core reported, all of it or, with an error, nothing:
// then the same report can be given again. The checks after it have a try of
// their own with every report and never cost what was counted.
func (s *InboundService) AddTraffic(inboundTraffics []*xray.Traffic, clientTraffics []*xray.ClientTraffic) (err error, needRestart bool) {
	err = writeTx(func(tx *gorm.DB) error {
		if err := s.addInboundTraffic(tx, inboundTraffics); err != nil {
			return err
		}
		if err := s.addClientTraffic(tx, clientTraffics); err != nil {
			return err
		}
		if err := keepUsage(tx, inboundTraffics, clientTraffics); err != nil {
			return err
		}
		check := func(what string, f func(tx *gorm.DB) (bool, int64, error)) {
			var restart bool
			var count int64
			err := tx.Transaction(func(tx *gorm.DB) (err error) {
				restart, count, err = f(tx)
				return err
			})
			needRestart = needRestart || restart
			if err != nil {
				logger.Warning("Error in ", what, ": ", err)
			} else if count > 0 {
				logger.Debugf("%s: %d", what, count)
			}
		}
		check("renewing clients", s.autoRenewClients)
		check("disabling clients that ran out", s.disableInvalidClients)
		check("checking shared limits", func(tx *gorm.DB) (bool, int64, error) {
			restart, err := s.syncPeople(tx)
			return restart, 0, err
		})
		check("disabling inbounds that ran out", s.disableInvalidInbounds)
		return nil
	})
	return err, needRestart
}

func (s *InboundService) addInboundTraffic(tx *gorm.DB, traffics []*xray.Traffic) error {
	if len(traffics) == 0 {
		return nil
	}

	var err error

	for _, traffic := range traffics {
		if traffic.IsInbound {
			err = tx.Model(&model.Inbound{}).Where("tag = ?", traffic.Tag).
				Updates(map[string]interface{}{
					"up":   gorm.Expr("up + ?", traffic.Up),
					"down": gorm.Expr("down + ?", traffic.Down),
				}).Error
			if err != nil {
				return err
			}
		}
	}
	return nil
}

type newExpiryTime struct {
	Email         string
	NewExpiryTime int64
}

func (s *InboundService) addClientTraffic(tx *gorm.DB, traffics []*xray.ClientTraffic) (err error) {
	if traffics, err = currentNames(tx, traffics); err != nil || len(traffics) == 0 {
		return err
	}

	emails := make([]string, 0, len(traffics))
	for _, traffic := range traffics {
		emails = append(emails, traffic.Email)
	}
	dbClientTraffics := make([]*xray.ClientTraffic, 0, len(traffics))
	for i := 0; i < len(emails); i += safeBatchSize {
		end := i + safeBatchSize
		if end > len(emails) {
			end = len(emails)
		}

		batchClientTraffics := make([]*xray.ClientTraffic, 0, end-i)
		err = tx.Model(xray.ClientTraffic{}).Where("email IN ?", emails[i:end]).Find(&batchClientTraffics).Error
		if err != nil {
			return err
		}
		dbClientTraffics = append(dbClientTraffics, batchClientTraffics...)
	}

	// Avoid empty slice error
	if len(dbClientTraffics) == 0 {
		return nil
	}

	since := map[string]int64{}
	for _, t := range traffics {
		since[t.Email] = t.Since
	}
	now := time.Now().UnixMilli()
	inboundExpiryTimeMap := make(map[int][]newExpiryTime, 0)
	for index, t := range dbClientTraffics {
		at := now
		if v := since[t.Email]; v > 0 && v < now {
			at = v // a backup tells of it later
		}
		if t.ExpiryTime > 0 && t.Started > at {
			end := t.ExpiryTime - (t.Started - at)
			ids, err := s.startedEarlier(tx, t, at, end)
			if err != nil {
				return err
			}
			for _, o := range dbClientTraffics { // these are saved below
				if slices.Contains(ids, o.Id) {
					o.ExpiryTime, o.Started = end, at
				}
			}
		}
		if t.ExpiryTime < 0 {
			newClientExpiryTime := at - t.ExpiryTime
			t.Started = at
			newExpiryTime := newExpiryTime{
				Email:         t.Email,
				NewExpiryTime: newClientExpiryTime,
			}
			inboundExpiryTimeMap[t.InboundId] = append(inboundExpiryTimeMap[t.InboundId], newExpiryTime)
			dbClientTraffics[index].ExpiryTime = newClientExpiryTime
		}
	}

	err = s.adjustTraffics(tx, inboundExpiryTimeMap)
	if err != nil {
		return err
	}

	for dbTraffic_index := range dbClientTraffics {
		for traffic_index := range traffics {
			if dbClientTraffics[dbTraffic_index].Email == traffics[traffic_index].Email {
				dbClientTraffics[dbTraffic_index].Up += traffics[traffic_index].Up
				dbClientTraffics[dbTraffic_index].Down += traffics[traffic_index].Down
				break
			}
		}
	}

	if err = addPersonDays(tx, dbClientTraffics, traffics); err != nil {
		return err
	}

	for i := 0; i < len(dbClientTraffics); i += safeBatchSize {
		end := i + safeBatchSize
		if end > len(dbClientTraffics) {
			end = len(dbClientTraffics)
		}

		err = tx.Save(dbClientTraffics[i:end]).Error
		if err != nil {
			return err
		}
	}

	return nil
}

// currentNames gives the clients of a report the names they have now: the core
// tells of the seconds before a change under the old one, a backup of much more.
// What a deleted one used goes straight to the person it belonged to.
func currentNames(tx *gorm.DB, cl []*xray.ClientTraffic) ([]*xray.ClientTraffic, error) {
	var known []string
	is := map[string]bool{}
	for part := range slices.Chunk(cl, safeBatchSize) {
		names := make([]string, 0, len(part))
		for _, t := range part {
			names = append(names, t.Email)
		}
		if err := tx.Model(&xray.ClientTraffic{}).Where("email IN ?", names).Pluck("email", &known).Error; err != nil {
			return nil, err
		}
		for _, n := range known {
			is[n] = true
		}
	}
	sum := map[string]*xray.ClientTraffic{}
	out := []*xray.ClientTraffic{}
	add := func(email string, t *xray.ClientTraffic) {
		if sum[email] == nil {
			sum[email] = &xray.ClientTraffic{Email: email}
			out = append(out, sum[email])
		}
		sum[email].Up += t.Up
		sum[email].Down += t.Down
		if t.Since > 0 && (sum[email].Since == 0 || t.Since < sum[email].Since) {
			sum[email].Since = t.Since
		}
	}
	for _, t := range cl {
		if is[t.Email] {
			add(t.Email, t)
			continue
		}
		if t.Up+t.Down == 0 {
			continue
		}
		var was model.FormerName
		if err := tx.Where("email = ?", t.Email).Limit(1).Find(&was).Error; err != nil {
			return nil, err
		}
		var row xray.ClientTraffic
		if was.TrafficId > 0 {
			if err := tx.Where("id = ? AND person_id = ?", was.TrafficId, was.PersonId).Limit(1).Find(&row).Error; err != nil {
				return nil, err
			}
		}
		switch {
		case row.Id > 0:
			add(row.Email, t)
		case was.PersonId > 0:
			if err := keepForPerson(tx, was.PersonId, t); err != nil {
				return nil, err
			}
		default:
			logger.Debug("traffic of a client nobody knows: ", t.Email)
		}
	}
	return out, nil
}

// keepForPerson counts for somebody what a config of theirs used that is gone.
func keepForPerson(tx *gorm.DB, person int, t *xray.ClientTraffic) error {
	res := tx.Model(&model.Person{}).Where("id = ?", person).Updates(map[string]any{
		"kept_up": gorm.Expr("kept_up + ?", t.Up), "kept_down": gorm.Expr("kept_down + ?", t.Down)})
	if res.Error != nil || res.RowsAffected == 0 { // none: deleted as well
		return res.Error
	}
	ghost := []*xray.ClientTraffic{{Email: t.Email, PersonId: person}}
	return addPersonDays(tx, ghost, []*xray.ClientTraffic{t})
}

// startedEarlier moves a term back that began with a use the backup saw first:
// the main server was away and counted from the first use it saw itself.
func (s *InboundService) startedEarlier(tx *gorm.DB, t *xray.ClientTraffic, at, end int64) ([]int, error) {
	was := t.ExpiryTime
	rows := []xray.ClientTraffic{*t}
	if t.PersonId > 0 {
		res := tx.Model(&model.Person{}).Where("id = ? AND shared = ? AND expiry_time = ?", t.PersonId, true, was).Update("expiry_time", end)
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected > 0 {
			rows = nil
			if err := tx.Where("person_id = ? AND expiry_time = ?", t.PersonId, was).Find(&rows).Error; err != nil {
				return nil, err
			}
		}
	}
	byInbound, ids := map[int][]newExpiryTime{}, []int{}
	for _, r := range rows {
		ids = append(ids, r.Id)
		byInbound[r.InboundId] = append(byInbound[r.InboundId], newExpiryTime{Email: r.Email, NewExpiryTime: end})
	}
	if err := s.adjustTraffics(tx, byInbound); err != nil {
		return nil, err
	}
	return ids, tx.Model(&xray.ClientTraffic{}).Where("id IN ?", ids).Updates(map[string]any{"expiry_time": end, "started": at}).Error
}

func (s *InboundService) adjustTraffics(tx *gorm.DB, inboundExpiryTimeMap map[int][]newExpiryTime) error {
	if len(inboundExpiryTimeMap) == 0 {
		return nil
	}

	inboundIds := make([]int, 0)
	for inId := range inboundExpiryTimeMap {
		inboundIds = append(inboundIds, inId)
	}
	inbounds := make([]*model.Inbound, 0, len(inboundIds))
	for i := 0; i < len(inboundIds); i += safeBatchSize {
		end := i + safeBatchSize
		if end > len(inboundIds) {
			end = len(inboundIds)
		}

		batchInbounds := make([]*model.Inbound, 0, end-i)
		err := tx.Model(model.Inbound{}).Where("id IN ?", inboundIds[i:end]).Find(&batchInbounds).Error
		if err != nil {
			return err
		}
		inbounds = append(inbounds, batchInbounds...)
	}
	for inbound_index := range inbounds {
		settings := map[string]interface{}{}
		json.Unmarshal([]byte(inbounds[inbound_index].Settings), &settings)
		clients, ok := settings["clients"].([]interface{})
		inbEmails := inboundExpiryTimeMap[inbounds[inbound_index].Id]
		if ok {
			var newClients []interface{}
			for client_index := range clients {
				c := clients[client_index].(map[string]interface{})
				for index := range inbEmails {
					if c["email"] == inbEmails[index].Email {
						c["expiryTime"] = inbEmails[index].NewExpiryTime
						break
					}
				}
				newClients = append(newClients, interface{}(c))
			}
			settings["clients"] = newClients
			modifiedSettings, err := json.MarshalIndent(settings, "", "  ")
			if err != nil {
				return err
			}

			inbounds[inbound_index].Settings = string(modifiedSettings)
		}
	}

	for i := 0; i < len(inbounds); i += safeBatchSize {
		end := i + safeBatchSize
		if end > len(inbounds) {
			end = len(inbounds)
		}

		err := tx.Save(inbounds[i:end]).Error
		if err != nil {
			return err
		}
	}

	return nil
}

func (s *InboundService) autoRenewClients(tx *gorm.DB) (bool, int64, error) {
	// check for time expired
	var traffics []*xray.ClientTraffic
	now := time.Now().Unix() * 1000
	var err, err1 error

	err = tx.Model(xray.ClientTraffic{}).Where("reset > 0 and expiry_time > 0 and expiry_time <= ?", now).Find(&traffics).Error
	if err != nil {
		return false, 0, err
	}
	// return if there is no client to renew
	if len(traffics) == 0 {
		return false, 0, nil
	}

	var inbound_ids []int
	var inbounds []*model.Inbound
	needRestart := false
	var done []*xray.ClientTraffic // those whose config is really there
	var clientsToAdd []struct {
		protocol string
		tag      string
		client   map[string]interface{}
	}

	for _, traffic := range traffics {
		inbound_ids = append(inbound_ids, traffic.InboundId)
	}
	err = tx.Model(model.Inbound{}).Where("id IN ?", inbound_ids).Find(&inbounds).Error
	if err != nil {
		return false, 0, err
	}
	for inbound_index := range inbounds {
		settings := map[string]interface{}{}
		json.Unmarshal([]byte(inbounds[inbound_index].Settings), &settings)
		clients, ok := settings["clients"].([]interface{})
		if !ok {
			continue
		}
		for client_index := range clients {
			c := clients[client_index].(map[string]interface{})
			for traffic_index, traffic := range traffics {
				if traffic.Email == c["email"].(string) {
					newExpiryTime := traffic.ExpiryTime
					for newExpiryTime < now {
						newExpiryTime += (int64(traffic.Reset) * 86400000)
					}
					c["expiryTime"] = newExpiryTime
					traffics[traffic_index].ExpiryTime = newExpiryTime
					traffics[traffic_index].Down = 0
					traffics[traffic_index].Up = 0
					traffics[traffic_index].Term++
					traffics[traffic_index].Started = 0
					if !traffic.Enable {
						traffics[traffic_index].Enable = true
						clientsToAdd = append(clientsToAdd,
							struct {
								protocol string
								tag      string
								client   map[string]interface{}
							}{
								protocol: string(inbounds[inbound_index].Protocol),
								tag:      inbounds[inbound_index].Tag,
								client:   xrayUserPayload(settings, clientOf(c)),
							})
					}
					clients[client_index] = interface{}(c)
					done = append(done, traffics[traffic_index])
					break
				}
			}
		}
		settings["clients"] = clients
		newSettings, err := json.MarshalIndent(settings, "", "  ")
		if err != nil {
			return false, 0, err
		}
		inbounds[inbound_index].Settings = string(newSettings)
	}
	if len(inbounds) > 0 {
		err = tx.Save(inbounds).Error
		if err != nil {
			return false, 0, err
		}
	}
	if len(done) == 0 {
		return false, 0, nil
	}
	var renewed []int
	var emails []string
	for _, traffic := range done {
		renewed = append(renewed, traffic.PersonId)
		emails = append(emails, traffic.Email)
	}
	if err = pastForPeople(tx, "email IN ?", emails); err != nil {
		return false, 0, err
	}
	err = tx.Save(done).Error
	if err != nil {
		return false, 0, err
	}
	if err = forgetKept(tx, "shared = ? AND id IN ?", true, renewed); err != nil {
		return false, 0, err
	}
	if p != nil {
		err1 = s.xrayApi.Init(p.GetAPIAddr())
		if err1 != nil {
			return true, int64(len(done)), nil
		}
		for _, clientToAdd := range clientsToAdd {
			err1 = s.xrayApi.AddUser(clientToAdd.protocol, clientToAdd.tag, clientToAdd.client)
			if err1 != nil {
				needRestart = true
			}
		}
		s.xrayApi.Close()
	}
	return needRestart, int64(len(done)), nil
}

func (s *InboundService) disableInvalidInbounds(tx *gorm.DB) (bool, int64, error) {
	now := time.Now().Unix() * 1000
	needRestart := false

	if p != nil {
		var tags []string
		err := tx.Table("inbounds").
			Select("inbounds.tag").
			Where("((total > 0 and up + down >= total) or (expiry_time > 0 and expiry_time <= ?)) and enable = ?", now, true).
			Scan(&tags).Error
		if err != nil {
			return false, 0, err
		}
		s.xrayApi.Init(p.GetAPIAddr())
		for _, tag := range tags {
			err1 := s.xrayApi.DelInbound(tag)
			if err1 == nil {
				logger.Debug("Inbound disabled by api:", tag)
			} else {
				logger.Debug("Error in disabling inbound by api:", err1)
				needRestart = true
			}
		}
		s.xrayApi.Close()
	}

	result := tx.Model(model.Inbound{}).
		Where("((total > 0 and up + down >= total) or (expiry_time > 0 and expiry_time <= ?)) and enable = ?", now, true).
		Update("enable", false)
	err := result.Error
	count := result.RowsAffected
	return needRestart, count, err
}

func (s *InboundService) collectClientOnlineIPs(email string) []string {
	ipMap, err := s.xrayApi.GetUserOnlineIpList(email)
	if err != nil {
		logger.Debug("get online ip list failed for ", email, ": ", err)
		return nil
	}
	ips := make([]string, 0, len(ipMap))
	for ip := range ipMap {
		ips = append(ips, RealAddr(ip))
	}
	return ips
}

// liveUser is a client as the running core knows it.
type liveUser struct {
	Tag   string
	Port  int
	Email string
}

// dropUsers takes users out of the running core and reports whether it has
// to be restarted instead.
func (s *InboundService) dropUsers(results []liveUser) (needRestart bool) {
	if len(results) == 0 || p == nil {
		return false
	}
	s.xrayApi.Init(p.GetAPIAddr())
	defer s.xrayApi.Close()
	for _, result := range results {
		onlineIPs := s.collectClientOnlineIPs(result.Email)
		err1 := s.xrayApi.RemoveUser(result.Tag, result.Email)
		if err1 == nil {
			logger.Debug("Client disabled by api:", result.Email)
			blockIPsForPort(onlineIPs, uint16(result.Port))
			// nobody else is interrupted for this: what cannot be closed runs out
			cutOff(onlineIPs, strconv.Itoa(result.Port))
		} else {
			if strings.Contains(err1.Error(), fmt.Sprintf("User %s not found.", result.Email)) {
				logger.Debug("User is already disabled. Nothing to do more...")
			} else {
				logger.Debug("Error in disabling client by api:", err1)
				needRestart = true
			}
		}
	}
	return needRestart
}

func (s *InboundService) disableInvalidClients(tx *gorm.DB) (bool, int64, error) {
	now := time.Now().Unix() * 1000
	needRestart := false

	if p != nil {
		var results []liveUser

		err := tx.Table("inbounds").
			Select("inbounds.tag, inbounds.port, client_traffics.email").
			Joins("JOIN client_traffics ON inbounds.id = client_traffics.inbound_id").
			Where("((client_traffics.total > 0 AND client_traffics.up + client_traffics.down >= client_traffics.total) OR (client_traffics.expiry_time > 0 AND client_traffics.expiry_time <= ?)) AND client_traffics.enable = ?", now, true).
			Scan(&results).Error
		if err != nil {
			return false, 0, err
		}
		needRestart = s.dropUsers(results)
	}
	result := tx.Model(xray.ClientTraffic{}).
		Where("((total > 0 and up + down >= total) or (expiry_time > 0 and expiry_time <= ?)) and enable = ?", now, true).
		Update("enable", false)
	err := result.Error
	count := result.RowsAffected
	return needRestart, count, err
}

func (s *InboundService) AddClientStat(tx *gorm.DB, inboundId int, client *model.Client) error {
	clientTraffic := xray.ClientTraffic{}
	clientTraffic.InboundId = inboundId
	clientTraffic.Email = client.Email
	clientTraffic.Total = client.TotalGB
	clientTraffic.ExpiryTime = client.ExpiryTime
	clientTraffic.Enable = client.Enable
	clientTraffic.Up = 0
	clientTraffic.Down = 0
	clientTraffic.Reset = client.Reset
	result := tx.Create(&clientTraffic)
	err := result.Error
	return err
}

// newStat begins the count of a client whose name no inbound has yet. A row
// that is there nevertheless was left behind by one that is gone.
func (s *InboundService) newStat(inboundId int, client *model.Client) error {
	if client.Email == "" {
		return nil
	}
	if err := s.dropStats("email = ?", client.Email); err != nil {
		return err
	}
	return s.AddClientStat(s.tx, inboundId, client)
}

func (s *InboundService) UpdateClientStat(tx *gorm.DB, email string, client *model.Client) error {
	if email != client.Email {
		if err := rememberNames(tx, "email = ?", email); err != nil {
			return err
		}
	}
	result := tx.Model(xray.ClientTraffic{}).
		Where("email = ?", email).
		Updates(map[string]interface{}{
			"enable":      client.Enable,
			"email":       client.Email,
			"total":       client.TotalGB,
			"expiry_time": client.ExpiryTime,
			"reset":       client.Reset,
			// SQLite reads the values from before the change here
			"term":    gorm.Expr("term + (expiry_time >= 0 AND ? < 0)", client.ExpiryTime),
			"started": gorm.Expr("CASE WHEN expiry_time = ? THEN started ELSE 0 END", client.ExpiryTime),
		})
	err := result.Error
	return err
}

// forgetKept starts these people's count again, together with their configs.
// What they used until now moves to their past.
func forgetKept(tx *gorm.DB, where string, args ...any) error {
	return tx.Model(&model.Person{}).Where("kept_up + kept_down > 0").Where(where, args...).
		Updates(map[string]any{"past_up": gorm.Expr("past_up + kept_up"), "past_down": gorm.Expr("past_down + kept_down"),
			"kept_up": 0, "kept_down": 0}).Error
}

// keepForPeople is called before clients' numbers are deleted: what somebody
// used does not become less because a config is taken away.
func keepForPeople(tx *gorm.DB, where string, args ...any) error {
	return addForPeople(tx, "kept", where, args...)
}

// pastForPeople is called before clients' numbers go back to zero.
func pastForPeople(tx *gorm.DB, where string, args ...any) error {
	return addForPeople(tx, "past", where, args...)
}

func addForPeople(tx *gorm.DB, to, where string, args ...any) error {
	var sums []xray.ClientTraffic
	if err := tx.Model(&xray.ClientTraffic{}).Select("person_id, SUM(up) AS up, SUM(down) AS down").
		Where("person_id > 0").Where(where, args...).Group("person_id").Scan(&sums).Error; err != nil {
		return err
	}
	for _, t := range sums {
		if t.Up+t.Down == 0 {
			continue
		}
		if err := tx.Model(&model.Person{}).Where("id = ?", t.PersonId).Updates(map[string]any{
			to + "_up": gorm.Expr(to+"_up + ?", t.Up), to + "_down": gorm.Expr(to+"_down + ?", t.Down)}).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *InboundService) DelClientStat(tx *gorm.DB, email string) error {
	return (&InboundService{tx: tx}).dropStats("email = ?", email)
}

// dropStats deletes clients' numbers; what people used stays with them.
func (s *InboundService) dropStats(where string, args ...any) error {
	if err := rememberNames(s.tx, where, args...); err != nil {
		return err
	}
	if err := keepForPeople(s.tx, where, args...); err != nil {
		return err
	}
	return s.tx.Where(where, args...).Delete(xray.ClientTraffic{}).Error
}

// rememberNames is called before clients get another name or are deleted. A
// backup may still report what they used under the old one.
func rememberNames(tx *gorm.DB, where string, args ...any) error {
	var ts []xray.ClientTraffic
	if err := tx.Where(where, args...).Find(&ts).Error; err != nil || len(ts) == 0 {
		return err
	}
	rows := make([]model.FormerName, 0, len(ts))
	for _, t := range ts {
		rows = append(rows, model.FormerName{Email: t.Email, TrafficId: t.Id, PersonId: t.PersonId, At: time.Now().Unix()})
	}
	return tx.Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(rows, 200).Error
}

func (s *InboundService) ResetClientTraffic(id int, clientEmail string) (bool, error) {
	traffic, err := s.GetClientTrafficByEmail(clientEmail)
	if err != nil {
		return false, err
	}
	if traffic == nil {
		return false, common.NewError("no traffic record of", clientEmail)
	}

	var back *model.Client
	var inbound *model.Inbound
	var settings map[string]interface{}
	if !traffic.Enable {
		if inbound, err = s.GetInbound(id); err != nil {
			return false, err
		}
		clients, err := s.GetClients(inbound)
		if err != nil {
			return false, err
		}
		for _, client := range clients {
			if client.Email == clientEmail && client.Enable {
				if err = json.Unmarshal([]byte(inbound.Settings), &settings); err != nil {
					return false, err
				}
				back = &client
				break
			}
		}
	}

	return s.write(func(w *InboundService) error {
		if err := pastForPeople(w.tx, "email = ?", clientEmail); err != nil {
			return err
		}
		if err := w.tx.Model(&xray.ClientTraffic{}).Where("email = ?", clientEmail).
			Updates(map[string]any{"up": 0, "down": 0, "enable": true, "term": gorm.Expr("term + 1")}).Error; err != nil {
			return err
		}
		if back != nil {
			w.later(func() (needRestart bool) {
				s.xrayApi.Init(p.GetAPIAddr())
				err1 := s.xrayApi.AddUser(string(inbound.Protocol), inbound.Tag, xrayUserPayload(settings, back))
				if err1 == nil {
					logger.Debug("Client enabled due to reset traffic:", clientEmail)
				} else {
					logger.Debug("Error in enabling client by api:", err1)
					needRestart = true
				}
				s.xrayApi.Close()
				return needRestart
			})
		}
		return nil
	})
}

func (s *InboundService) ResetAllClientTraffics(id int) error {
	whereText := "inbound_id = ?"
	if id == -1 {
		whereText = "inbound_id > ?"
	}
	_, err := s.write(func(w *InboundService) error {
		if err := pastForPeople(w.tx, whereText, id); err != nil {
			return err
		}
		if err := w.tx.Model(xray.ClientTraffic{}).Where(whereText, id).
			Updates(map[string]interface{}{"enable": true, "up": 0, "down": 0, "term": gorm.Expr("term + 1")}).Error; err != nil {
			return err
		}
		if id == -1 {
			return forgetKept(w.tx, "1 = 1")
		}
		return nil
	})
	return err
}

func (s *InboundService) ResetAllTraffics() error {
	db := s.conn()

	result := db.Model(model.Inbound{}).
		Where("user_id > ?", 0).
		Updates(map[string]interface{}{"up": 0, "down": 0})

	err := result.Error
	return err
}

func (s *InboundService) DelDepletedClients(id int) error {
	_, err := s.write(func(w *InboundService) error { return w.delDepleted(id) })
	return err
}

func (s *InboundService) delDepleted(id int) (err error) {
	tx := s.tx
	whereText := "reset = 0 and inbound_id "
	if id < 0 {
		whereText += "> ?"
	} else {
		whereText += "= ?"
	}

	depletedClients := []xray.ClientTraffic{}
	err = tx.Model(xray.ClientTraffic{}).Where(whereText+" and enable = ?", id, false).Select("inbound_id, GROUP_CONCAT(email) as email").Group("inbound_id").Find(&depletedClients).Error
	if err != nil {
		return err
	}

	for _, depletedClient := range depletedClients {
		emails := strings.Split(depletedClient.Email, ",")
		oldInbound, err := s.GetInbound(depletedClient.InboundId)
		if err != nil {
			return err
		}
		var oldSettings map[string]interface{}
		err = json.Unmarshal([]byte(oldInbound.Settings), &oldSettings)
		if err != nil {
			return err
		}

		oldClients, _ := oldSettings["clients"].([]interface{})
		newClients := []interface{}{}
		for _, client := range oldClients {
			deplete := false
			c := client.(map[string]interface{})
			for _, email := range emails {
				if email == c["email"].(string) {
					deplete = true
					break
				}
			}
			if !deplete {
				newClients = append(newClients, client)
			}
		}
		oldSettings["clients"] = newClients

		newSettings, err := json.MarshalIndent(oldSettings, "", "  ")
		if err != nil {
			return err
		}

		oldInbound.Settings = string(newSettings)
		err = tx.Save(oldInbound).Error
		if err != nil {
			return err
		}
	}

	return s.dropStats(whereText+" and enable = ?", id, false)
}

func (s *InboundService) GetClientTrafficTgBot(tgid string, tguname string) ([]*xray.ClientTraffic, error) {
	db := s.conn()
	var traffics []*xray.ClientTraffic
	err := db.Model(xray.ClientTraffic{}).Where(`email IN(
		SELECT JSON_EXTRACT(client.value, '$.email') as email
		FROM inbounds,
	  	JSON_EACH(JSON_EXTRACT(inbounds.settings, '$.clients')) AS client
		WHERE
	  	JSON_EXTRACT(client.value, '$.tgId') in (?,?)
		)`, tgid, tguname).Find(&traffics).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			logger.Warning(err)
			return nil, err
		}
	}
	return traffics, err
}

func (s *InboundService) GetClientTrafficByEmail(email string) (traffic *xray.ClientTraffic, err error) {
	db := s.conn()
	var traffics []*xray.ClientTraffic

	err = db.Model(xray.ClientTraffic{}).Where("email = ?", email).Find(&traffics).Error
	if err != nil {
		logger.Warning(err)
		return nil, err
	}
	if len(traffics) > 0 {
		return traffics[0], nil
	}

	return nil, nil
}

func (s *InboundService) GetClientTrafficByID(id string) ([]xray.ClientTraffic, error) {
	db := s.conn()
	var traffics []xray.ClientTraffic

	err := db.Model(xray.ClientTraffic{}).Where(`email IN(
		SELECT JSON_EXTRACT(client.value, '$.email') as email
		FROM inbounds,
	  	JSON_EACH(JSON_EXTRACT(inbounds.settings, '$.clients')) AS client
		WHERE
	  	JSON_EXTRACT(client.value, '$.id') in (?)
		)`, id).Find(&traffics).Error

	if err != nil {
		logger.Debug(err)
		return nil, err
	}
	return traffics, err
}

func (s *InboundService) SearchClientTraffic(query string) (traffic *xray.ClientTraffic, err error) {
	db := s.conn()
	inbound := &model.Inbound{}
	traffic = &xray.ClientTraffic{}

	err = db.Model(model.Inbound{}).Where("settings like ?", "%\""+query+"\"%").First(inbound).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			logger.Warning(err)
			return nil, err
		}
	}
	traffic.InboundId = inbound.Id

	// get settings clients
	settings := map[string][]model.Client{}
	json.Unmarshal([]byte(inbound.Settings), &settings)
	clients := settings["clients"]
	for _, client := range clients {
		if client.ID == query && client.Email != "" {
			traffic.Email = client.Email
			break
		}
		if client.Password == query && client.Email != "" {
			traffic.Email = client.Email
			break
		}
	}
	if traffic.Email == "" {
		return nil, err
	}
	err = db.Model(xray.ClientTraffic{}).Where("email = ?", traffic.Email).First(traffic).Error
	if err != nil {
		logger.Warning(err)
		return nil, err
	}
	return traffic, err
}

func (s *InboundService) SearchInbounds(query string) ([]*model.Inbound, error) {
	db := s.conn()
	var inbounds []*model.Inbound
	err := db.Model(model.Inbound{}).Preload("ClientStats").Where("remark like ?", "%"+query+"%").Find(&inbounds).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return nil, err
	}
	return inbounds, nil
}

func (s *InboundService) GetInboundTags() (string, error) {
	db := s.conn()
	var inboundTags []string
	err := db.Model(model.Inbound{}).Select("tag").Find(&inboundTags).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return "", err
	}
	tags, _ := json.Marshal(inboundTags)
	return string(tags), nil
}

func (s *InboundService) GetClientReverseTags() (string, error) {
	db := s.conn()
	var rawTags []string
	err := db.Raw(`
		SELECT DISTINCT JSON_EXTRACT(client.value, '$.reverse.tag')
		FROM inbounds,
			JSON_EACH(JSON_EXTRACT(inbounds.settings, '$.clients')) AS client
		WHERE inbounds.protocol = 'vless'
		  AND JSON_EXTRACT(client.value, '$.reverse.tag') IS NOT NULL
		  AND JSON_EXTRACT(client.value, '$.reverse.tag') != ''
	`).Scan(&rawTags).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return "[]", err
	}
	result, _ := json.Marshal(rawTags)
	return string(result), nil
}

// checkInboundForCore builds the inbound with Xray-core's own config code, as
// GetXrayConfig sends it, so that one the core refuses is not saved: it
// would keep all of Xray from starting.
func checkInboundForCore(inbound *model.Inbound) error {
	probe := *inbound
	config, _, err := coreInbound(&probe)
	if err != nil {
		return err
	}
	return xray.CheckInboundForCore(config)
}

// clientOf reads a client as stored in an inbound's settings.
func clientOf(raw map[string]interface{}) *model.Client {
	client := &model.Client{}
	if data, err := json.Marshal(raw); err == nil {
		json.Unmarshal(data, client)
	}
	return client
}

// liveInbound is the inbound as the running core gets it, the same as in the
// config file: without users that are off or out of quota. include is false
// when it should not run at all.
func liveInbound(inbound *model.Inbound) (inboundJson []byte, include bool) {
	probe := *inbound
	config, include, err := coreInbound(&probe)
	if err != nil {
		logger.Debug("Unable to build inbound config:", err)
		return nil, true // let the API refuse it, which restarts the core
	}
	inboundJson, _ = json.MarshalIndent(config, "", "  ")
	return inboundJson, include
}
