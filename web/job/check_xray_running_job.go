package job

import "github.com/alireza0/x-ui/web/service"

type CheckXrayRunningJob struct {
	xrayService service.XrayService

	checkTime int
}

func NewCheckXrayRunningJob() *CheckXrayRunningJob {
	return new(CheckXrayRunningJob)
}

func (j *CheckXrayRunningJob) Run() {
	service.LookSlim()
	if j.xrayService.IsXrayRunning() || service.Slim() || service.MirrorAsleep() {
		j.checkTime = 0
		return
	}
	j.checkTime++
	if j.checkTime < 2 {
		return
	}
	j.xrayService.SetToNeedRestart()
}
