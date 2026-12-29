package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/common"
	"github.com/alireza0/x-ui/util/sys"
	"github.com/alireza0/x-ui/web/session"
	"github.com/alireza0/x-ui/xray"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"
)

type ProcessState string

const (
	Running ProcessState = "Running"
	Stop    ProcessState = "Stop"
	Error   ProcessState = "Error"
)

type Status struct {
	T        time.Time `json:"-"`
	Cpu      float64   `json:"cpu"`
	CpuCount int       `json:"cpuCount"`
	Mem      struct {
		Current uint64 `json:"current"`
		Total   uint64 `json:"total"`
	} `json:"mem"`
	Swap struct {
		Current uint64 `json:"current"`
		Total   uint64 `json:"total"`
	} `json:"swap"`
	Disk struct {
		Current uint64 `json:"current"`
		Total   uint64 `json:"total"`
	} `json:"disk"`
	Xray struct {
		State    ProcessState `json:"state"`
		ErrorMsg string       `json:"errorMsg"`
		Version  string       `json:"version"`
	} `json:"xray"`
	Uptime   uint64    `json:"uptime"`
	Loads    []float64 `json:"loads"`
	TcpCount int       `json:"tcpCount"`
	UdpCount int       `json:"udpCount"`
	NetIO    struct {
		Up   uint64 `json:"up"`
		Down uint64 `json:"down"`
	} `json:"netIO"`
	NetTraffic struct {
		Sent uint64 `json:"sent"`
		Recv uint64 `json:"recv"`
	} `json:"netTraffic"`
	AppStats struct {
		Threads uint32 `json:"threads"`
		Mem     uint64 `json:"mem"`     // of the panel
		XrayMem uint64 `json:"xrayMem"` // of all cores, the tunnels' too
		Uptime  uint64 `json:"uptime"`
	} `json:"appStats"`
	HostInfo struct {
		HostName string `json:"hostname"`
		Ipv4     string `json:"ipv4"`
		Ipv6     string `json:"ipv6"`
	} `json:"hostInfo"`
}

type Release struct {
	TagName string `json:"tag_name"`
	Id      uint   `json:"id"`
	Test    bool   `json:"prerelease"`
}

type ServerService struct {
	xrayService        XrayService
	inboundService     InboundService
	outboundService    OutboundService
	routingRuleService RoutingRuleService
}

func (s *ServerService) GetStatus(lastStatus *Status) *Status {
	now := time.Now()
	status := &Status{
		T: now,
	}

	percents, err := cpu.Percent(0, false)
	if err != nil {
		logger.Warning("get cpu percent failed:", err)
	} else {
		status.Cpu = percents[0]
	}

	upTime, err := host.Uptime()
	if err != nil {
		logger.Warning("get uptime failed:", err)
	} else {
		status.Uptime = upTime
	}

	memInfo, err := mem.VirtualMemory()
	if err != nil {
		logger.Warning("get virtual memory failed:", err)
	} else {
		status.Mem.Current = memInfo.Used
		status.Mem.Total = memInfo.Total
	}

	swapInfo, err := mem.SwapMemory()
	if err != nil {
		logger.Warning("get swap memory failed:", err)
	} else {
		status.Swap.Current = swapInfo.Used
		status.Swap.Total = swapInfo.Total
	}

	distInfo, err := disk.Usage("/")
	if err != nil {
		logger.Warning("get dist usage failed:", err)
	} else {
		status.Disk.Current = distInfo.Used
		status.Disk.Total = distInfo.Total
	}

	avgState, err := load.Avg()
	if err != nil {
		logger.Warning("get load avg failed:", err)
	} else {
		status.Loads = []float64{avgState.Load1, avgState.Load5, avgState.Load15}
	}

	status.NetTraffic.Sent, status.NetTraffic.Recv, err = serverTraffic()
	if err != nil {
		logger.Warning("get io counters failed:", err)
	} else if lastStatus != nil {
		seconds := now.Sub(lastStatus.T).Seconds()
		status.NetIO.Up = rate(lastStatus.NetTraffic.Sent, status.NetTraffic.Sent, seconds)
		status.NetIO.Down = rate(lastStatus.NetTraffic.Recv, status.NetTraffic.Recv, seconds)
	}

	status.TcpCount, err = sys.GetTCPCount()
	if err != nil {
		logger.Warning("get tcp connections failed:", err)
	}

	status.UdpCount, err = sys.GetUDPCount()
	if err != nil {
		logger.Warning("get udp connections failed:", err)
	}

	if s.xrayService.IsXrayRunning() {
		status.Xray.State = Running
		status.Xray.ErrorMsg = ""
	} else {
		err := s.xrayService.GetXrayErr()
		if err != nil {
			status.Xray.State = Error
		} else {
			status.Xray.State = Stop
		}
		status.Xray.ErrorMsg = s.xrayService.GetXrayResult()
	}
	status.Xray.Version = s.xrayService.GetXrayVersion()

	status.AppStats.Mem = sys.MemoryOf(os.Getpid())
	status.AppStats.XrayMem = 0
	for _, pid := range corePids() {
		status.AppStats.XrayMem += sys.MemoryOf(pid)
	}
	status.AppStats.Threads = uint32(runtime.NumGoroutine())
	status.CpuCount = runtime.NumCPU()
	if p != nil && p.IsRunning() {
		status.AppStats.Uptime = p.GetUptime()
	} else {
		status.AppStats.Uptime = 0
	}

	status.HostInfo.HostName, _ = os.Hostname()

	// get ip address
	netInterfaces, _ := net.Interfaces()
	for i := 0; i < len(netInterfaces); i++ {
		if len(netInterfaces[i].Flags) > 2 && netInterfaces[i].Flags[0] == "up" && netInterfaces[i].Flags[1] != "loopback" {
			addrs := netInterfaces[i].Addrs

			for _, address := range addrs {
				if strings.Contains(address.Addr, ".") {
					status.HostInfo.Ipv4 += address.Addr + " "
				} else if address.Addr[0:6] != "fe80::" {
					status.HostInfo.Ipv6 += address.Addr + " "
				}
			}
		}
	}

	return status
}

func (s *ServerService) GetXrayVersions() ([]string, error) {
	url := "https://api.github.com/repos/XTLS/Xray-core/releases"
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Get(url)
	if err != nil {
		return nil, err
	}

	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the list of Xray versions: GitHub answered %s", resp.Status)
	}
	buffer := bytes.NewBuffer(make([]byte, 8192))
	buffer.Reset()
	_, err = buffer.ReadFrom(resp.Body)
	if err != nil {
		return nil, err
	}

	releases := make([]Release, 0)
	err = json.Unmarshal(buffer.Bytes(), &releases)
	if err != nil {
		return nil, err
	}
	var versions []string
	coreNews.take(releases)
	for _, release := range releases {
		versions = append(versions, release.TagName)
		// Limit: v26.11.9
		if release.Id <= 438773896 {
			break
		}
	}
	return versions, nil
}

func (s *ServerService) StopXrayService() (string error) {
	err := s.xrayService.StopXray()
	if err != nil {
		logger.Error("stop xray failed:", err)
		return err
	}

	return nil
}

// RestartXrayService reports it when Xray does not come up.
func (s *ServerService) RestartXrayService() error {
	var err error
	if Slim() || MirrorAsleep() {
		err = s.xrayService.RestartXray(true)
	} else {
		err = startCore(&s.xrayService, coreGlance)
	}
	if err != nil {
		logger.Error("start xray failed:", err)
	}
	return err
}

// UpdateXray changes the Xray version here and on every server of the network.
func (s *ServerService) UpdateXray(version string) error {
	return (&RolloutService{}).SetCore(version)
}

func (s *ServerService) GetLogs(count string, level string, syslog string) []string {
	c, _ := strconv.Atoi(count)
	var lines []string

	if syslog == "true" {
		// Check if running on Windows - journalctl is not available
		if runtime.GOOS == "windows" {
			return []string{"Syslog is not supported on Windows. Please use application logs instead by unchecking the 'Syslog' option."}
		}

		// Validate and sanitize count parameter
		countInt, err := strconv.Atoi(count)
		if err != nil || countInt < 1 || countInt > 10000 {
			return []string{"Invalid count parameter - must be a number between 1 and 10000"}
		}

		// Validate level parameter - only allow valid syslog levels
		validLevels := map[string]bool{
			"0": true, "emerg": true,
			"1": true, "alert": true,
			"2": true, "crit": true,
			"3": true, "err": true,
			"4": true, "warning": true,
			"5": true, "notice": true,
			"6": true, "info": true,
			"7": true, "debug": true,
		}
		if !validLevels[level] {
			return []string{"Invalid level parameter - must be a valid syslog level"}
		}

		// Use hardcoded command with validated parameters
		cmd := exec.Command("journalctl", "-u", "shabah", "--no-pager", "-n", strconv.Itoa(countInt), "-p", level)
		var out bytes.Buffer
		cmd.Stdout = &out
		err = cmd.Run()
		if err != nil {
			return []string{"Failed to run journalctl command! Make sure systemd is available and the shabah service is registered."}
		}
		lines = strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	} else {
		lines = logger.GetLogs(c, level)
	}

	return lines
}

func (s *ServerService) GetConfigJson() (interface{}, error) {
	config, err := s.xrayService.GetXrayConfig()
	if err != nil {
		return nil, err
	}
	contents, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return nil, err
	}

	var jsonData interface{}
	err = json.Unmarshal(contents, &jsonData)
	if err != nil {
		return nil, err
	}

	return jsonData, nil
}

// withCopy calls f with a copy of the database that is complete also while
// clients are using this server, and has nobody's login to the panel in it.
func withCopy(f func(path string) error) error {
	dir, err := os.MkdirTemp(config.GetDBFolderPath(), "copy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, filepath.Base(config.GetDBPath()))
	if err := errors.Join(database.Copy(path), database.ValidateSQLiteDB(path)); err != nil {
		return err
	}
	return f(path)
}

func (s *ServerService) GetDb() (b []byte, err error) {
	err = withCopy(func(path string) (err error) {
		b, err = os.ReadFile(path)
		return err
	})
	return b, err
}

// removedServers are the keys of servers that were taken out of the network.
func removedServers() (keys []string, err error) {
	err = database.GetDB().Raw(`SELECT DISTINCT public_key FROM nodes WHERE status = 'revoked' AND public_key <> ''
		AND public_key NOT IN (SELECT public_key FROM nodes WHERE status <> 'revoked')`).Scan(&keys).Error
	return keys, err
}

// keepRemoved: a backup from before a server was removed must not let it in
// again. It can join with a new code, like any other.
func keepRemoved(keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	return database.GetDB().Model(&model.Node{}).Where("public_key IN ? AND status <> 'revoked'", keys).
		Updates(map[string]any{"status": "revoked", "serial": "", "cert_pem": "", "challenge": ""}).Error
}

// CoreRefuses: Xray does not run with the restored database.
type CoreRefuses struct{ Why error }

func (e *CoreRefuses) Error() string {
	return "Xray does not start with this backup, so everything is as it was: " + e.Why.Error()
}

func (e *CoreRefuses) Unwrap() error { return e.Why }

func (s *ServerService) ImportDB(file multipart.File) error {
	_, err := s.RestoreDB(file, false)
	return err
}

// RestoreDB replaces the database with the one in file. It counts only when
// Xray runs with it: otherwise the one from before is back, unless the admin
// wants the backup anyway, to repair it here. Then why Xray does not run is
// returned beside no error.
func (s *ServerService) RestoreDB(file multipart.File, anyway bool) (core error, err error) {
	if !installMu.TryLock() {
		return nil, ErrUpdateBusy
	}
	defer installMu.Unlock()

	isValidDb, err := database.IsSQLiteDB(file)
	if err != nil {
		return nil, common.NewErrorf("Error checking db file format: %v", err)
	}
	if !isValidDb {
		return nil, common.NewError("Invalid db file format")
	}
	if _, err = file.Seek(0, 0); err != nil {
		return nil, common.NewErrorf("Error resetting file reader: %v", err)
	}

	dbPath := config.GetDBPath()
	temp, err := os.CreateTemp(config.GetDBFolderPath(), "restore-*.db") // 0600
	if err != nil {
		return nil, common.NewErrorf("Error creating temporary db file: %v", err)
	}
	defer os.Remove(temp.Name())
	_, err = io.Copy(temp, file)
	if err = errors.Join(err, temp.Sync(), temp.Close()); err != nil {
		return nil, common.NewErrorf("Error saving db: %v", err)
	}
	// no migrations or side effects yet
	if err = database.ValidatePanelDB(temp.Name()); err != nil {
		return nil, common.NewErrorf("Invalid or corrupt db file: %v", err)
	}

	ran := s.xrayService.IsXrayRunning()
	again := func() {
		if !ran {
			return
		}
		if err := startCore(&s.xrayService, coreSettleTime); err != nil {
			logger.Error("Xray after the restore was undone: ", err)
		}
	}
	gone, err := removedServers()
	if err != nil {
		return nil, err
	}
	if err = database.SwapIn(dbPath, temp.Name()); err != nil {
		return nil, common.NewErrorf("Error replacing the db: %v", err)
	}
	back := func(why error) error {
		if err := database.SwapBack(dbPath); err != nil {
			return common.NewErrorf("%v, and the database from before could not be opened: %v", why, err)
		}
		again()
		return why
	}
	if err = database.InitDB(dbPath); err != nil {
		return nil, back(common.NewErrorf("Error migrating db: %v", err))
	}
	if err = keepRemoved(gone); err != nil {
		return nil, back(common.NewErrorf("Error keeping the removed servers out: %v", err))
	}
	if Slim() || MirrorAsleep() {
		err = s.xrayService.RestartXray(true) // which stops it: nothing here for it to do
	} else {
		core = startCore(&s.xrayService, coreSettleTime)
	}
	if err != nil {
		return nil, back(err)
	}
	if core != nil && !anyway {
		return nil, back(&CoreRefuses{core})
	}
	// whoever was logged in was so with the login from before
	if err = session.EndAll(database.GetDB()); err != nil {
		return nil, back(common.NewErrorf("Error ending the sessions: %v", err))
	}
	if err = database.Settle(dbPath); err != nil {
		return nil, back(common.NewErrorf("Error finishing the restore: %v", err))
	}
	return core, nil
}

func (s *ServerService) GetNewX25519Cert() (interface{}, error) {
	// Run the command
	cmd := exec.Command(xray.GetBinaryPath(), "x25519")
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if err != nil {
		return nil, err
	}

	lines := strings.Split(out.String(), "\n")

	privateKeyLine := strings.Split(lines[0], ":")
	publicKeyLine := strings.Split(lines[1], ":")

	privateKey := strings.TrimSpace(privateKeyLine[1])
	publicKey := strings.TrimSpace(publicKeyLine[1])

	keyPair := map[string]interface{}{
		"privateKey": privateKey,
		"publicKey":  publicKey,
	}

	return keyPair, nil
}

func (s *ServerService) GetNewmldsa65() (any, error) {
	// Run the command
	cmd := exec.Command(xray.GetBinaryPath(), "mldsa65")
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if err != nil {
		return nil, err
	}

	lines := strings.Split(out.String(), "\n")

	SeedLine := strings.Split(lines[0], ":")
	VerifyLine := strings.Split(lines[1], ":")

	seed := strings.TrimSpace(SeedLine[1])
	verify := strings.TrimSpace(VerifyLine[1])

	keyPair := map[string]any{
		"seed":   seed,
		"verify": verify,
	}

	return keyPair, nil
}

func (s *ServerService) GetNewEchCert(sni string) (interface{}, error) {
	// Run the command
	cmd := exec.Command(xray.GetBinaryPath(), "tls", "ech", "--serverName", sni)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if err != nil {
		return nil, err
	}

	lines := strings.Split(out.String(), "\n")
	if len(lines) < 4 {
		return nil, common.NewError("invalid ech cert")
	}

	configList := lines[1]
	serverKeys := lines[3]

	return map[string]interface{}{
		"echServerKeys": serverKeys,
		"echConfigList": configList,
	}, nil
}

func (s *ServerService) GetNewVlessEnc() (any, error) {
	cmd := exec.Command(xray.GetBinaryPath(), "vlessenc")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}

	lines := strings.Split(out.String(), "\n")
	var auths []map[string]string
	var current map[string]string

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Authentication:") {
			if current != nil {
				auths = append(auths, current)
			}
			current = map[string]string{
				"label": strings.TrimSpace(strings.TrimPrefix(line, "Authentication:")),
			}
		} else if strings.HasPrefix(line, `"decryption"`) || strings.HasPrefix(line, `"encryption"`) {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 && current != nil {
				key := strings.Trim(parts[0], `" `)
				val := strings.Trim(parts[1], `" `)
				current[key] = val
			}
		}
	}

	if current != nil {
		auths = append(auths, current)
	}

	return map[string]any{
		"auths": auths,
	}, nil
}
