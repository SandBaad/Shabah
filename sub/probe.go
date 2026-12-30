package sub

import (
	"encoding/json"
	"errors"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/web/service"
)

func init() {
	service.SetupProbe = backupProbe
	service.PlannedLinks = plannedLinks
	service.MovedForGood = movedForGood
}

// plannedLinks are the links of a client that does not exist. Both servers say
// the same for the same name, or one of them would send people elsewhere.
func plannedLinks(host string) []string {
	s := NewSubService(false, "-ieo")
	s.address, s.plan = host, true
	var ins []*model.Inbound
	if database.GetDB().Where("enable = ?", true).Order("id").Find(&ins).Error != nil {
		return []string{"unreadable"}
	}
	out := []string{}
	for _, in := range ins {
		set := map[string]any{}
		if json.Unmarshal([]byte(in.Settings), &set) != nil {
			continue
		}
		set["clients"] = []any{map[string]any{"id": "00000000-0000-4000-8000-000000000000", "email": "check", "password": "check", "auth": "check", "enable": true, "subId": "check"}}
		b, _ := json.Marshal(set)
		in.Settings = string(b)
		withBackup(in, host)
		if l := s.getLink(in, "check"); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// backupProbe is the outbound of a client's config that leads to the backup,
// exactly as its link says it.
func backupProbe(in *model.Inbound, client model.Client) (json.RawMessage, error) {
	set := service.SettingService{}
	host, _ := set.GetSubDomain()
	hosts, _, ok := service.ShareHosts()
	if !ok {
		return nil, errors.New("there is no backup")
	}
	if host == "" {
		host = hosts.Main
	}
	one := *in
	hosts.Moved = false // the row for the backup, also while everything leads there
	rowsForBackup(&one, host, hosts, false)
	stream := map[string]any{}
	if json.Unmarshal([]byte(one.StreamSettings), &stream) != nil {
		return nil, errors.New("unreadable config")
	}
	rows, _ := stream["externalProxy"].([]any)
	for _, x := range rows {
		if ep, _ := x.(map[string]any); ep["backup"] == true {
			stream["externalProxy"] = []any{ep}
			b, _ := json.Marshal(stream)
			one.StreamSettings = string(b)
			l := NewSubJsonService("", "", NewSubService(false, "-ieo")).getConfig(&one, client, host)
			var c struct {
				Outbounds []json.RawMessage `json:"outbounds"`
			}
			if len(l) == 0 || json.Unmarshal(l[0], &c) != nil || len(c.Outbounds) == 0 {
				return nil, errors.New("no app config for it")
			}
			return c.Outbounds[0], nil
		}
	}
	return nil, service.ErrNotDirect
}
