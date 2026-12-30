package model

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/alireza0/x-ui/util/json_util"
	"github.com/alireza0/x-ui/xray"
)

type Protocol string

const (
	VMess       Protocol = "vmess"
	VLESS       Protocol = "vless"
	Dokodemo    Protocol = "Dokodemo-door"
	Http        Protocol = "http"
	Trojan      Protocol = "trojan"
	Shadowsocks Protocol = "shadowsocks"
	Hysteria    Protocol = "hysteria"
	Wireguard   Protocol = "wireguard"
	Masque      Protocol = "masque"
)

type User struct {
	Id       int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Username string `json:"username"`
	Password string `json:"-"` // a hash, see util/password
}

// AdminSession is one login to the panel. Hash is of the token in the browser's
// cookie; the token itself is nowhere here.
type AdminSession struct {
	Hash      string `gorm:"primaryKey"`
	UserId    int
	CreatedAt int64
	FreshAt   int64 // the password was given last
	ExpiresAt int64 `gorm:"index"`
}

type Inbound struct {
	Id          int                  `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	UserId      int                  `json:"-"`
	Up          int64                `json:"up" form:"up"`
	Down        int64                `json:"down" form:"down"`
	Total       int64                `json:"total" form:"total"`
	Remark      string               `json:"remark" form:"remark"`
	Enable      bool                 `json:"enable" form:"enable"`
	ExpiryTime  int64                `json:"expiryTime" form:"expiryTime"`
	ClientStats []xray.ClientTraffic `gorm:"foreignKey:InboundId;references:Id" json:"clientStats" form:"clientStats"`

	// config part
	Listen string `json:"listen" form:"listen"`
	Port   int    `json:"port" form:"port"`
	// more ports or ranges the inbound listens on, such as "20000-20010"
	// for Hysteria's port hopping; share links keep Port
	ExtraPorts     string   `json:"extraPorts" form:"extraPorts"`
	Protocol       Protocol `json:"protocol" form:"protocol"`
	Settings       string   `json:"settings" form:"settings"`
	StreamSettings string   `json:"streamSettings" form:"streamSettings"`
	Tag            string   `json:"tag" form:"tag" gorm:"unique"`
	Sniffing       string   `json:"sniffing" form:"sniffing"`
}

type Outbound struct {
	Id             int    `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Up             int64  `json:"up" form:"up"`
	Down           int64  `json:"down" form:"down"`
	Sort           int    `json:"sort" form:"sort"`
	SendThrough    string `json:"sendThrough" form:"sendThrough"`
	Protocol       string `json:"protocol" form:"protocol"`
	Settings       string `json:"settings" form:"settings"`
	Tag            string `json:"tag" form:"tag" gorm:"unique"`
	StreamSettings string `json:"streamSettings" form:"streamSettings"`
	ProxySettings  string `json:"proxySettings" form:"proxySettings"`
	Mux            string `json:"mux" form:"mux"`
	TargetStrategy string `json:"targetStrategy" form:"targetStrategy"`
}

type RoutingRule struct {
	Id      int    `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Tag     string `json:"tag" form:"tag" gorm:"unique"`
	Sort    int    `json:"sort" form:"sort"`
	RawJson string `json:"rawJson" form:"rawJson"`
}

func (r *RoutingRule) RuleJSON() ([]byte, error) {
	var raw map[string]interface{}
	if len(r.RawJson) > 0 {
		if err := json.Unmarshal([]byte(r.RawJson), &raw); err != nil {
			return nil, err
		}
	} else {
		raw = map[string]interface{}{"type": "field"}
	}
	if r.Tag != "" {
		raw["ruleTag"] = r.Tag
	}
	return json.Marshal(raw)
}

func (o *Outbound) GenXrayOutboundConfig() *xray.OutboundConfig {
	cfg := &xray.OutboundConfig{
		Protocol:       o.Protocol,
		Tag:            o.Tag,
		TargetStrategy: o.TargetStrategy,
	}
	if o.SendThrough != "" {
		cfg.SendThrough = json_util.RawMessage(fmt.Sprintf("\"%s\"", o.SendThrough))
	}
	if len(o.Settings) > 0 {
		cfg.Settings = json_util.RawMessage(o.Settings)
	} else {
		cfg.Settings = json_util.RawMessage("{}")
	}
	if len(o.StreamSettings) > 0 {
		cfg.StreamSettings = json_util.RawMessage(o.StreamSettings)
	}
	if len(o.ProxySettings) > 0 {
		cfg.ProxySettings = json_util.RawMessage(o.ProxySettings)
	}
	if len(o.Mux) > 0 {
		cfg.Mux = json_util.RawMessage(o.Mux)
	}
	return cfg
}

func (i *Inbound) GenXrayInboundConfig() *xray.InboundConfig {
	listen := i.Listen
	if listen != "" {
		listen = fmt.Sprintf("\"%v\"", listen)
	}
	settings := i.Settings
	if i.Protocol == Wireguard {
		settings = wireguardClientsAsPeers(settings)
	}
	port := strconv.Itoa(i.Port)
	if extra := strings.TrimSpace(i.ExtraPorts); extra != "" {
		port = strconv.Quote(port + "," + extra)
	}
	return &xray.InboundConfig{
		Listen:         json_util.RawMessage(listen),
		Port:           json_util.RawMessage(port),
		Protocol:       string(i.Protocol),
		Settings:       json_util.RawMessage(settings),
		StreamSettings: json_util.RawMessage(i.StreamSettings),
		Tag:            i.Tag,
		Sniffing:       json_util.RawMessage(i.Sniffing),
	}
}

func wireguardClientsAsPeers(settings string) string {
	var raw map[string]any
	if err := json.Unmarshal([]byte(settings), &raw); err != nil {
		return settings
	}
	clients, ok := raw["clients"]
	if !ok {
		return settings
	}
	delete(raw, "clients")
	raw["peers"] = clients
	converted, err := json.Marshal(raw)
	if err != nil {
		return settings
	}
	return string(converted)
}

type Setting struct {
	Id    int    `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Key   string `json:"key" form:"key"`
	Value string `json:"value" form:"value"`
}

type ClientReverse struct {
	Tag      string               `json:"tag"`
	Sniffing json_util.RawMessage `json:"sniffing,omitempty"`
}
type Client struct {
	ID       string         `json:"id,omitempty"`
	Password string         `json:"password,omitempty"`
	Auth     string         `json:"auth,omitempty"`
	Pass     string         `json:"pass,omitempty"` // MASQUE; the email is the username
	Flow     string         `json:"flow,omitempty"`
	Reverse  *ClientReverse `json:"reverse,omitempty"`

	// WireGuard peer credentials. PrivateKey never reaches the Xray config; the
	// panel only stores it to hand the user a ready-made .conf file.
	PublicKey    string   `json:"publicKey,omitempty"`
	PrivateKey   string   `json:"privateKey,omitempty"`
	PreSharedKey string   `json:"preSharedKey,omitempty"`
	AllowedIPs   []string `json:"allowedIPs,omitempty"`
	KeepAlive    uint32   `json:"keepAlive,omitempty"`

	Email      string `json:"email"`
	TotalGB    int64  `json:"totalGB" form:"totalGB"`
	LimitIP    uint16 `json:"limitIp" form:"limitIp"`
	ExpiryTime int64  `json:"expiryTime" form:"expiryTime"`
	Enable     bool   `json:"enable" form:"enable"`
	TgID       string `json:"tgId" form:"tgId"`
	SubID      string `json:"subId" form:"subId"`
	Reset      int    `json:"reset" form:"reset"`
}

type VLESSSettings struct {
	Clients    []Client `json:"clients"`
	Decryption string   `json:"decryption"`
	Encryption string   `json:"encryption"`
	Fallbacks  []any    `json:"fallbacks"`
}

// Node is another Shabah server that joined this panel's network.
type Node struct {
	Id          int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Name        string `json:"name"`   // unique among live servers (partial index)
	Role        string `json:"role"`   // entry, exit, backup
	Status      string `json:"status"` // pending, active, revoked
	PublicKey   string `json:"-"`
	Fingerprint string `json:"fingerprint"`
	Challenge   string `json:"-"`
	Serial      string `json:"-"`
	CertPEM     string `json:"-"`        // issued certificate, re-sent if the first reply got lost
	Address     string `json:"address"`  // where its heartbeats come from (may be a tunnel address)
	PublicIP    string `json:"publicIp"` // what the server reports as its own public IPv4
	Endpoint    string `json:"endpoint"` // owner-approved public IPv4 for private tunnels (overrides PublicIP)
	Version     string `json:"version"`
	Info        string `json:"info"` // last heartbeat, JSON
	LastSeen    int64  `json:"lastSeen"`
	CreatedAt   int64  `json:"createdAt"`
	Own         bool   `json:"own"` // an entry server that may have configs of its own
	// a backup of this panel's own server: "live" serves its users all the
	// time, "sleep" only while the main server is lost
	Mirror     string `json:"mirror"`
	MirrorWake bool   `json:"mirrorWake"` // woken by hand
	MirrorSeq  int64  `json:"-"`          // the last usage report counted
}

// NodeInvite is a single-use join code (only its hash is stored).
type NodeInvite struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	CodeHash  string `json:"-" gorm:"uniqueIndex"`
	ExpiresAt int64  `json:"expiresAt"`
	UsedBy    string `json:"-"` // public key that redeemed it
	CreatedAt int64  `json:"createdAt"`
	// set when the code is for an existing server that will join again
	// (keeps its id, so its routes stay)
	ReplaceId int `json:"replaceId"`
}

// Relay forwards a TCP port on an entry server to a port on an exit server.
// Node id 0 means this (main) panel's own server.
type Relay struct {
	Id         int    `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Remark     string `json:"remark" form:"remark"`
	EntryNode  int    `json:"entryNode" form:"entryNode" gorm:"uniqueIndex:ux_relay_entry_port"`
	ListenPort int    `json:"listenPort" form:"listenPort" gorm:"uniqueIndex:ux_relay_entry_port"`
	ExitNode   int    `json:"exitNode" form:"exitNode"`
	TargetHost string `json:"targetHost" form:"targetHost"` // empty: the exit server's own address
	TargetPort int    `json:"targetPort" form:"targetPort"`
	Mode       string `json:"mode" form:"mode"` // "private": through a Shabah GRE tunnel (default); "direct": exit's public address
	Enable     bool   `json:"enable" form:"enable"`
	Issue      string `json:"issue" form:"-" gorm:"-"` // why its inbound cannot answer; only for display
}

// TunnelPair is one private GRE tunnel between an entry and an exit server.
// The /30 and key stay reserved while the pair exists.
type TunnelPair struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	EntryNode int    `json:"entryNode" gorm:"uniqueIndex:ux_tunnel_pair"`
	ExitNode  int    `json:"exitNode" gorm:"uniqueIndex:ux_tunnel_pair"`
	Net       string `json:"net" gorm:"uniqueIndex"` // e.g. 10.213.0.4/30: entry = +1, exit = +2
	Key       uint32 `json:"key"`
	MTU       int    `json:"mtu"`
	CreatedAt int64  `json:"createdAt"`
	Ways      string `json:"-"`     // keys and ports of the other ways to carry it, JSON
	Fixed     string `json:"fixed"` // the way it uses while the choice is not left to the servers; empty: GRE
}

// MirrorUsage is traffic a backup counted and the main panel does not know of
// yet. Key is "c:" and a client's email or "i:" and an inbound's tag.
type MirrorUsage struct {
	Key   string `gorm:"primaryKey"`
	Up    int64
	Down  int64
	Name  string // email or tag it was counted under
	RowId int    // whose it is: a name can go to somebody else
	Term  int64
	Since int64 // the first of it, in ms
}

// MirrorNote is something a person did on a backup that the main panel does not
// know of yet: a new device, or their own choice about ads.
type MirrorNote struct {
	Id       int    `gorm:"primaryKey;autoIncrement"`
	Kind     string `gorm:"uniqueIndex:ux_mirror_note"`
	PersonId int    `gorm:"uniqueIndex:ux_mirror_note"`
	Key      string `gorm:"uniqueIndex:ux_mirror_note"`
	At       int64
	Event    string // this very change; a later one has another
}

// EntryMeter is the traffic counter of a server in Iran as it was last told,
// and what the owner knows about its limit.
type EntryMeter struct {
	NodeId int `gorm:"primaryKey;autoIncrement:false"`
	Boot   string
	Up     int64
	Down   int64
	At     int64
	Rough  bool
	Limit  int64  // bytes a month
	Day    int    // the month starts on
	Count  string // both, up, down
	Base   int64  // used when the owner looked at the provider's page
	BaseAt int64
	// everything counted since the first word, and what of it was before BaseAt
	SumUp    int64
	SumDown  int64
	BaseUp   int64
	BaseDown int64
}

// EntryTraffic is what a server in Iran used in ten minutes.
type EntryTraffic struct {
	NodeId int   `gorm:"primaryKey;autoIncrement:false"`
	At     int64 `gorm:"primaryKey;autoIncrement:false"`
	Up     int64
	Down   int64
}

// MirrorReceipt is a note the main panel has dealt with. It is not dealt with
// twice, even if the answer got lost and the note comes again.
type MirrorReceipt struct {
	Event string `gorm:"primaryKey"`
	At    int64  `gorm:"index"`
}

// FormerName is what a client was called before, or a deleted one: a backup that
// was out of reach may report traffic under it later.
type FormerName struct {
	Email     string `gorm:"primaryKey"`
	TrafficId int
	PersonId  int
	At        int64
}

// CtlLink is a GRE link that carries only the server-network traffic of one
// node, for places where direct connections to the main panel are filtered.
// Entry side (node) = +1, main panel = +2.
type CtlLink struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	NodeId    int    `json:"nodeId" gorm:"index"`
	CodeHash  string `json:"-" gorm:"index"`
	PeerIP    string `json:"peerIp"`
	Net       string `json:"net" gorm:"uniqueIndex"`
	Key       uint32 `json:"key"`
	MTU       int    `json:"mtu"`
	CreatedAt int64  `json:"createdAt"`
}

// Person is one user of this server. The configs a person may use are clients
// in the chosen inbounds that carry the person's subscription id; each keeps
// its own email, so the panel can tell which config is in use.
type Person struct {
	Id         int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Name       string `json:"name" gorm:"uniqueIndex"`
	Enable     bool   `json:"enable"`
	Total      int64  `json:"total"`      // bytes for all configs together, 0 = no limit
	ExpiryTime int64  `json:"expiryTime"` // ms; negative: that long after first use
	Reset      int    `json:"reset"`      // renew every so many days
	LimitIP    uint16 `json:"limitIp"`    // per config
	TgID       string `json:"tgId"`
	SubID      string `json:"subId" gorm:"uniqueIndex"`
	Note       string `json:"note"`
	Group      string `json:"group" gorm:"column:group_name;index"`
	UUID       string `json:"uuid"`     // VLESS and VMess
	Password   string `json:"password"` // Trojan, Hysteria and MASQUE
	// false: configs made before people existed, each with its own limits;
	// saving the person once makes the limits shared
	Shared      bool  `json:"shared"`
	DeviceLimit int   `json:"deviceLimit"` // devices that may fetch the subscription, 0 = no limit
	LastOnline  int64 `json:"lastOnline"`  // unix seconds
	CreatedAt   int64 `json:"createdAt"`
	// used on configs that were taken away since the last reset; it still counts
	KeptUp   int64 `json:"keptUp" gorm:"not null;default:0"`
	KeptDown int64 `json:"keptDown" gorm:"not null;default:0"`
	// used before resets and renewals: not part of the quota, but never forgotten
	PastUp   int64 `json:"pastUp" gorm:"not null;default:0"`
	PastDown int64 `json:"pastDown" gorm:"not null;default:0"`
	// configs that were taken away, by inbound, as they were (JSON): given back,
	// they are the same again and work in the apps that still have them
	Taken string `json:"-" gorm:"not null;default:''"`
	Fresh bool   `json:"-" gorm:"-"` // while saving: new keys for the ones given back
	// ad blocking: 1 wants it, -1 does not, 0 has not chosen and gets what
	// the panel does for everybody
	Ads int `json:"ads" gorm:"not null;default:0"`
	// when that was chosen, in ms: a choice made on the backup before it is late
	AdsAt int64 `json:"-" gorm:"not null;default:0"`
	// the same for hiding adult content, which only the admin decides
	Adult    int   `json:"adult" gorm:"not null;default:0"`
	BackupAt int64 `json:"-" gorm:"default:0"` // last seen on the backup while it serves
	EntryAt  int64 `json:"-" gorm:"default:0"` // the same through a server in Iran
}

// PersonDevice is a device that fetched a person's subscription, as the app on
// it describes itself. The hardware id is only kept as a hash.
type PersonDevice struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	PersonId  int    `json:"personId" gorm:"uniqueIndex:ux_person_device"`
	Key       string `json:"-" gorm:"uniqueIndex:ux_person_device"`
	Exact     bool   `json:"exact"` // the app sent a hardware id
	Model     string `json:"model"`
	OS        string `json:"os"`
	OSVersion string `json:"osVersion"`
	App       string `json:"app"`
	UserAgent string `json:"userAgent"`
	LastIP    string `json:"lastIp"`
	Fetches   int    `json:"fetches"`
	FirstSeen int64  `json:"firstSeen"`
	LastSeen  int64  `json:"lastSeen"`
	Blocked   bool   `json:"blocked"`
	Undo      string `json:"-"` // the keys a block replaced, JSON
}

// PersonIP is an address a person's configs were used from.
type PersonIP struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	PersonId  int    `json:"personId" gorm:"uniqueIndex:ux_person_ip"`
	IP        string `json:"ip" gorm:"uniqueIndex:ux_person_ip"`
	Email     string `json:"email"`   // the config last used from it
	Net       string `json:"net"`     // network operator, once looked up
	Country   string `json:"country"` // two letters
	FirstSeen int64  `json:"firstSeen"`
	LastSeen  int64  `json:"lastSeen" gorm:"index"`
	Blocked   bool   `json:"blocked"`
}

// PersonDay is a person's traffic on one day (local date, 2006-01-02).
type PersonDay struct {
	PersonId int    `json:"-" gorm:"primaryKey;autoIncrement:false"`
	Day      string `json:"day" gorm:"primaryKey"`
	Up       int64  `json:"up"`
	Down     int64  `json:"down"`
}

// ReachMinute is what one server saw of one network during one minute:
// connections that got through, that froze on the way, and that never said a
// word after they were opened.
type ReachMinute struct {
	At      int64  `gorm:"primaryKey;autoIncrement:false"` // unix time of the minute
	Node    int    `gorm:"primaryKey;autoIncrement:false"` // 0 is this server
	Net     string `gorm:"primaryKey"`                     // AS number
	OK      int
	Long    int // those of them that got further than filters let any
	Frozen  int
	Mute    int
	People  int // addresses seen
	Packets int // packets a frozen connection got through, the middle value
	KB      int
}

// ReachNet names a network.
type ReachNet struct {
	ASN     string `gorm:"primaryKey"`
	Name    string
	Country string
	Usual   bool // clients were seen on it
}

// ReachVisit is somebody who knocked on a REALITY inbound without a valid key.
type ReachVisit struct {
	IP     string `json:"ip" gorm:"primaryKey"`
	Reason string `json:"reason" gorm:"primaryKey"` // knew, name, junk
	First  int64  `json:"first"`
	Last   int64  `json:"last" gorm:"index"`
	Count  int    `json:"count"`
	ASN    string `json:"-"`
	Asked  string `json:"asked"` // the server name it asked for
}

// ReachEvent is one finding, from when it was noticed until it was over.
type ReachEvent struct {
	Id    int    `gorm:"primaryKey;autoIncrement"`
	Key   string `gorm:"index"`
	Sense string
	Level int
	Code  string
	Args  string // JSON
	At    int64  `gorm:"index"`
	Until int64  // 0 while it lasts
}
