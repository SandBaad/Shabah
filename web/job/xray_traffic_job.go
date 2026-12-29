package job

import (
	"sync"

	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/web/service"
	"github.com/alireza0/x-ui/xray"
)

type XrayTrafficJob struct {
	xrayService     service.XrayService
	inboundService  service.InboundService
	outboundService service.OutboundService

	// reading the core's counters sets them to zero, so what could not be saved
	// waits here for the next time
	mu    sync.Mutex
	held  []*xray.Traffic
	heldC []*xray.ClientTraffic
	heldO []*xray.Traffic
}

func NewXrayTrafficJob() *XrayTrafficJob {
	return new(XrayTrafficJob)
}

func (j *XrayTrafficJob) Run() {
	if !j.xrayService.IsXrayRunning() {
		return
	}

	traffics, clientTraffics, err := j.xrayService.GetXrayTraffic()
	if err != nil {
		logger.Warning("get xray traffic failed:", err)
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.held, j.heldC = service.JoinTraffic(j.held, traffics), service.JoinClientTraffic(j.heldC, clientTraffics)
	err, needRestart := j.inboundService.AddTraffic(j.held, j.heldC)
	if err != nil {
		logger.Warning("traffic could not be saved, it is counted next time: ", err)
	} else {
		j.held, j.heldC = nil, nil
	}
	j.heldO = service.JoinTraffic(j.heldO, traffics)
	if err := j.outboundService.AddTraffic(j.heldO); err != nil {
		logger.Warning("outbound traffic could not be saved, it is counted next time: ", err)
	} else {
		j.heldO = nil
	}
	if needRestart {
		j.xrayService.SetToNeedRestart()
	}
}
