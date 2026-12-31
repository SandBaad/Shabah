package xray

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/common"
	"github.com/alireza0/x-ui/util/json_util"
)

func GetBinaryName() string {
	return fmt.Sprintf("xray-%s-%s", runtime.GOOS, runtime.GOARCH)
}

func GetBinaryPath() string {
	return config.GetBinFolderPath() + "/" + GetBinaryName()
}

func GetConfigPath() string {
	return config.GetBinFolderPath() + "/config.json"
}

func GetGeositePath() string {
	return config.GetBinFolderPath() + "/geosite.dat"
}

func GetGeoipPath() string {
	return config.GetBinFolderPath() + "/geoip.dat"
}

func stopProcess(p *Process) {
	p.Stop()
}

type Process struct {
	*process
}

func NewProcess(xrayConfig *Config) *Process {
	p := &Process{newProcess(xrayConfig)}
	runtime.SetFinalizer(p, stopProcess)
	return p
}

type process struct {
	// guards cmd, running and exitErr: the core ends on its own goroutine
	mu      sync.Mutex
	cmd     *exec.Cmd
	running bool

	version string
	apiAddr string

	onlineOutbounds []string

	config    *Config
	logWriter *LogWriter
	exitErr   error
	startTime time.Time
}

func (p *Process) ObservesRejections() bool {
	return p.logWriter.quiet || p.logWriter.observe
}

func newProcess(config *Config) *process {
	var sink struct {
		Error string `json:"error"`
		Level string `json:"loglevel"`
	}
	verbose := json.Unmarshal(config.LogConfig, &sink) == nil && sink.Error == "" && (sink.Level == "info" || sink.Level == "debug")
	return &process{
		version:   "Unknown",
		config:    config,
		logWriter: &LogWriter{quiet: config.Quiet, observe: verbose},
		startTime: time.Now(),
	}
}

// Pid is the core's process, 0 while there is none.
func (p *process) Pid() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running || p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *process) IsRunning() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running
}

func (p *process) GetErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitErr
}

func (p *process) setErr(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exitErr = err
}

func (p *process) GetResult() string {
	line, err := p.logWriter.LastLine(), p.GetErr()
	if len(line) == 0 && err != nil {
		return err.Error()
	}
	return line
}

func (p *process) GetVersion() string {
	return p.version
}

func (p *Process) GetAPIAddr() string {
	if p == nil {
		return ""
	}
	return p.apiAddr
}

func (p *Process) GetConfig() *Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.config
}

// SetRouting notes rules, and outbounds for them, that the running core was
// given through its API.
func (p *Process) SetRouting(routing json_util.RawMessage, outbounds ...OutboundConfig) {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := *p.config
	next.RouterConfig = routing
	next.OutboundConfigs = append(slices.Clone(next.OutboundConfigs), outbounds...)
	p.config = &next
}

func (p *Process) GetOnlineOutbounds() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.onlineOutbounds
}

func (p *Process) SetOnlineOutbounds(tags []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onlineOutbounds = tags
}

func (p *Process) GetUptime() uint64 {
	return uint64(time.Since(p.startTime).Seconds())
}

func (p *process) refreshAPIAddr() {
	p.apiAddr = p.config.API.Listen
}

func (p *process) refreshVersion() {
	cmd := exec.Command(GetBinaryPath(), "-version")
	data, err := cmd.Output()
	if err != nil {
		p.version = "Unknown"
	} else {
		datas := bytes.Split(data, []byte(" "))
		if len(datas) <= 1 {
			p.version = "Unknown"
		} else {
			p.version = string(datas[1])
		}
	}
}

// SetConfig notes what the running core has been changed to.
func (p *process) SetConfig(c *Config) { p.mu.Lock(); defer p.mu.Unlock(); p.config = c }

func (p *process) Start() (err error) {
	if p.IsRunning() {
		return errors.New("xray is already running")
	}

	defer func() {
		if err != nil {
			logger.Error("Failure in running xray-core process: ", err)
			p.setErr(err)
		}
	}()

	data, err := json.MarshalIndent(p.config, "", "  ")
	if err != nil {
		return common.NewErrorf("Failed to generate XRAY configuration files: %v", err)
	}
	configPath := GetConfigPath()
	err = os.WriteFile(configPath, data, 0o600) // every key is in it
	if err == nil && runtime.GOOS != "windows" {
		err = os.Chmod(configPath, 0o600) // one from before
	}
	if err != nil {
		return common.NewErrorf("Write the configuration file failed: %v", err)
	}

	cmd := exec.Command(GetBinaryPath(), "-c", configPath)
	cmd.Stdout = p.logWriter
	cmd.Stderr = p.logWriter
	if err := cmd.Start(); err != nil {
		return err
	}
	p.mu.Lock()
	p.cmd, p.running = cmd, true
	p.mu.Unlock()

	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		p.running = false
		if err != nil {
			p.exitErr = err
		}
		p.mu.Unlock()
		if err != nil {
			logger.Error("Failure in running xray-core: ", err)
		}
	}()

	p.refreshVersion()
	p.refreshAPIAddr()

	return nil
}

func (p *process) Stop() error {
	if !p.IsRunning() {
		return errors.New("xray is not running")
	}

	if runtime.GOOS == "windows" {
		return p.cmd.Process.Kill()
	} else {
		return p.cmd.Process.Signal(syscall.SIGTERM)
	}
}

func writeCrashReport(m []byte) error {
	crashReportPath := config.GetBinFolderPath() + "/core_crash_" + time.Now().Format("20060102_150405") + ".log"
	return os.WriteFile(crashReportPath, m, 0o600)
}
