package xray

type ClientTraffic struct {
	Id         int    `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	InboundId  int    `json:"inboundId" form:"inboundId"`
	Enable     bool   `json:"enable" form:"enable"`
	Email      string `json:"email" form:"email" gorm:"unique"`
	Up         int64  `json:"up" form:"up"`
	Down       int64  `json:"down" form:"down"`
	ExpiryTime int64  `json:"expiryTime" form:"expiryTime"`
	Total      int64  `json:"total" form:"total"`
	Reset      int    `json:"reset" form:"reset" gorm:"default:0"`
	PersonId   int    `json:"personId" form:"-" gorm:"default:0;index"`
	// Term counts how often this count began anew: a reset, a renewal, a new
	// "days after first use". What a backup reports late belongs to the term it
	// was used in. Started is when a first use began the term, in ms.
	Term    int64 `json:"-" form:"-" gorm:"default:0"`
	Started int64 `json:"-" form:"-" gorm:"default:0"`
	Since   int64 `json:"-" form:"-" gorm:"-"` // of a report: its first traffic, in ms
}
