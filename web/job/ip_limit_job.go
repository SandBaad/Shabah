package job

import (
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/web/service"
)

type IpLimitJob struct {
	xrayService service.XrayService
	runs        int
}

func NewIpLimitJob() *IpLimitJob {
	return new(IpLimitJob)
}

func (j *IpLimitJob) Run() {
	if err := j.xrayService.RefreshOnlineUsersCache(); err != nil {
		logger.Warning("refresh online users failed:", err)
		return
	}

	// who is online is looked up every second, the firewall every other one
	if j.runs++; j.runs%2 != 0 {
		return
	}
	service.ProcessIpLimitCron(j.xrayService.GetOnlineUsers())
}
