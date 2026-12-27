package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	stdnet "net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"
	_ "unsafe"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/sub"
	"github.com/alireza0/x-ui/util/proxyclient"
	"github.com/alireza0/x-ui/util/sys"
	"github.com/alireza0/x-ui/web"
	"github.com/alireza0/x-ui/web/global"
	"github.com/alireza0/x-ui/web/service"

	"github.com/op/go-logging"
	"github.com/shirou/gopsutil/v4/net"
)

func runWebServer() {
	log.Printf("%v %v", config.GetName(), config.GetVersion())

	switch config.GetLogLevel() {
	case config.Debug:
		logger.InitLogger(logging.DEBUG)
	case config.Info:
		logger.InitLogger(logging.INFO)
	case config.Warning:
		logger.InitLogger(logging.WARNING)
	case config.Error:
		logger.InitLogger(logging.ERROR)
	default:
		log.Fatal("unknown log level:", config.GetLogLevel())
	}

	err := database.InitDB(config.GetDBPath())
	if err != nil {
		log.Fatal(err)
	}

	var server *web.Server

	server = web.NewServer()
	global.SetWebServer(server)
	err = server.Start()
	if err != nil {
		log.Println(err)
		return
	}

	var subServer *sub.Server
	subServer = sub.NewServer()
	global.SetSubServer(subServer)

	if err := subServer.Start(); err != nil {
		// a busy port must not take the whole panel down
		logger.Error("the subscription server did not start:", err)
	}

	service.OnSlimChange(func() {
		if s := global.GetSubServer(); s != nil {
			if err := s.Reload(); err != nil {
				logger.Warning("the subscription server:", err)
			}
		}
	})

	sigCh := make(chan os.Signal, 1)
	// Trap shutdown signals
	signal.Notify(sigCh, syscall.SIGHUP, syscall.SIGTERM, sys.SIGUSR1)
	for {
		sig := <-sigCh

		switch sig {
		case syscall.SIGHUP:
			err := server.Stop()
			if err != nil {
				logger.Warning("stop server err:", err)
			}
			err = subServer.Stop()
			if err != nil {
				logger.Warning("stop server err:", err)
			}

			server = web.NewServer()
			global.SetWebServer(server)
			err = server.Start()
			if err != nil {
				log.Println(err)
				return
			}

			subServer = sub.NewServer()
			global.SetSubServer(subServer)

			if err := subServer.Start(); err != nil {
				logger.Error("the subscription server did not start:", err)
			}
		case sys.SIGUSR1:
			logger.Info("Received USR1 signal, restarting xray-core...")
			err := server.RestartXray()
			if err != nil {
				logger.Error("Failed to restart xray-core:", err)
			}
		default:
			server.Stop()
			subServer.Stop()
			return
		}
	}
}

func resetSetting() {
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		fmt.Println(err)
		return
	}

	settingService := service.SettingService{}
	err = settingService.ResetSettings()
	if err != nil {
		fmt.Println("reset setting failed:", err)
	} else {
		fmt.Println("reset setting success")
	}
}

func showSetting(show bool) {
	if show {
		settingService := service.SettingService{}
		port, err := settingService.GetPort()
		if err != nil {
			fmt.Println("get current port failed, error info:", err)
		}

		webBasePath, err := settingService.GetBasePath()
		if err != nil {
			fmt.Println("get webBasePath failed, error info:", err)
		}

		userService := service.UserService{}
		userModel, err := userService.GetFirstUser()
		if err != nil {
			fmt.Println("get current user info failed, error info:", err)
		}

		username := userModel.Username
		userpasswd := userModel.Password
		if username == "" || userpasswd == "" {
			fmt.Println("current username or password is empty")
		}

		fmt.Println("current panel settings as follows:")
		fmt.Println("username:", username)
		if strings.HasPrefix(userpasswd, "$2") && len(userpasswd) == 60 {
			userpasswd = "(the one you had in 3x-ui)"
		}
		fmt.Println("password:", userpasswd)
		fmt.Println("port:", port)
		if listen, _ := settingService.GetListen(); listen != "" {
			fmt.Println("listen:", listen)
		} else {
			fmt.Println("listen: all addresses")
		}
		if webBasePath != "" {
			fmt.Println("webBasePath:", webBasePath)
		} else {
			fmt.Println("webBasePath is not set")
		}
	}
}

func updateTgbotEnableSts(status bool) {
	settingService := service.SettingService{}
	currentTgSts, err := settingService.GetTgbotenabled()
	if err != nil {
		fmt.Println(err)
		return
	}
	logger.Infof("current enabletgbot status[%v],need update to status[%v]", currentTgSts, status)
	if currentTgSts != status {
		err := settingService.SetTgbotenabled(status)
		if err != nil {
			fmt.Println(err)
			return
		} else {
			logger.Infof("SetTgbotenabled[%v] success", status)
		}
	}
}

func updateTgbotSetting(tgBotToken string, tgBotChatid string, tgBotRuntime string, tgBotProxy string) {
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		fmt.Println(err)
		return
	}

	settingService := service.SettingService{}

	if tgBotToken != "" {
		err := settingService.SetTgBotToken(tgBotToken)
		if err != nil {
			fmt.Println(err)
			return
		} else {
			logger.Info("updateTgbotSetting tgBotToken success")
		}
	}

	if tgBotRuntime != "" {
		err := settingService.SetTgbotRuntime(tgBotRuntime)
		if err != nil {
			fmt.Println(err)
			return
		} else {
			logger.Infof("updateTgbotSetting tgBotRuntime[%s] success", tgBotRuntime)
		}
	}

	if tgBotChatid != "" {
		err := settingService.SetTgBotChatId(tgBotChatid)
		if err != nil {
			fmt.Println(err)
			return
		} else {
			logger.Info("updateTgbotSetting tgBotChatid success")
		}
	}

	if tgBotProxy != "" {
		// An empty flag means "leave it alone", so clearing the proxy needs a
		// word of its own.
		if tgBotProxy == "none" {
			tgBotProxy = ""
		} else if _, err := proxyclient.Parse(tgBotProxy); err != nil {
			fmt.Println(err)
			return
		}
		if err := settingService.SetTgBotProxy(tgBotProxy); err != nil {
			fmt.Println(err)
			return
		}
		logger.Info("updateTgbotSetting tgBotProxy success")
	}
}

func updateSetting(port int, username string, password string, webBasePath string) {
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		fmt.Println("Database initialization failed:", err)
		return
	}

	settingService := service.SettingService{}
	userService := service.UserService{}

	if port > 0 {
		err := settingService.SetPort(port)
		if err != nil {
			fmt.Println("Failed to set port:", err)
		} else {
			fmt.Printf("Port set successfully: %v\n", port)
		}
	}

	if username != "" || password != "" {
		err := userService.UpdateFirstUser(username, password)
		if err != nil {
			fmt.Println("Failed to update username and password:", err)
		} else {
			fmt.Println("Username and password updated successfully")
		}
	}

	if webBasePath != "" {
		err := settingService.SetBasePath(webBasePath)
		if err != nil {
			fmt.Println("Failed to set base URI path:", err)
		} else {
			fmt.Println("Base URI path set successfully")
		}
	}
}

// nodeCommand handles "x-ui node join|status|leave".
func nodeCommand(args []string) {
	if len(args) == 0 {
		fmt.Println("usage: shabah node join [code] | status | leave")
		return
	}
	switch args[0] {
	case "join":
		code := ""
		if len(args) >= 2 && args[1] != "-" {
			code = args[1]
		} else {
			// read the code from the terminal or a pipe so it stays out of shell history
			fmt.Fprint(os.Stderr, "Paste the join code from the main panel: ")
			line, _ := bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadString('\n')
			code = line
		}
		code = strings.TrimSpace(code)
		if code == "" {
			fmt.Println("usage: shabah node join [code]   (without a code it is read from the keyboard)")
			os.Exit(2)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := service.JoinCluster(ctx, code, os.Stdout); err != nil {
			fmt.Println("Join failed:", err)
			os.Exit(1)
		}
		fmt.Println("Restart the panel to start reporting: shabah restart")
	case "status":
		id := service.LoadNodeIdentity()
		if id == nil {
			fmt.Println("This server is not part of a network (single-server mode).")
			return
		}
		fmt.Printf("Name: %s\nRole: %s\nMain panel: %s\nNetwork: %s\n", id.Name, id.Role, id.Addr, id.Cluster)
	case "leave":
		// a backup brings its own configs back first, and those are in the database
		if err := database.InitDB(config.GetDBPath()); err != nil {
			fmt.Println("Failed:", err)
			os.Exit(1)
		}
		fmt.Println("Leaving, and telling the main panel (up to 30 seconds)...")
		confirmed, err := service.LeaveCluster(35*time.Second, 30*time.Second)
		if err != nil {
			fmt.Println("Failed:", err)
			os.Exit(1)
		}
		if confirmed {
			fmt.Println("This server left the network and the main panel was told.")
		} else {
			fmt.Println("This server left the network locally, but the main panel could not be reached.")
			fmt.Println("Remove it on the main panel too (Servers page).")
		}
	default:
		fmt.Println("usage: shabah node join [code] | status | leave")
	}
}

func updateListen(listen string) {
	if listen == "0.0.0.0" || listen == "all" {
		listen = ""
	} else if stdnet.ParseIP(listen) == nil {
		fmt.Println("Invalid listen address:", listen)
		return
	}
	if err := database.InitDB(config.GetDBPath()); err != nil {
		fmt.Println("Database initialization failed:", err)
		return
	}
	settingService := service.SettingService{}
	if err := settingService.SetListen(listen); err != nil {
		fmt.Println("Failed to set listen address:", err)
		return
	}
	if listen == "" {
		fmt.Println("Panel now listens on every address (restart Shabah to apply)")
	} else {
		fmt.Println("Panel now listens on", listen, "(restart Shabah to apply)")
	}
}

func updateMisc(subPort int, firewallMode, clusterListen, tunnelEndpoint string) {
	if err := database.InitDB(config.GetDBPath()); err != nil {
		fmt.Println("Database initialization failed:", err)
		return
	}
	s := service.SettingService{}
	if subPort > 0 {
		if subPort > 65535 {
			fmt.Println("Invalid subscription port:", subPort)
		} else if err := s.SetSubPort(subPort); err != nil {
			fmt.Println("Failed to set subscription port:", err)
		} else {
			fmt.Println("Subscription port set to", subPort)
		}
	}
	switch firewallMode {
	case "":
	case "on", "off":
		if err := s.SetFirewallManaged(firewallMode == "on"); err != nil {
			fmt.Println("Failed to change firewall mode:", err)
		} else {
			fmt.Println("Automatic firewall rules:", firewallMode)
		}
	default:
		fmt.Println("Use -firewall on or -firewall off")
	}
	set := func(key, val, label string, check func(string) bool) {
		if val == "" {
			return
		}
		if val == "none" {
			val = ""
		} else if !check(val) {
			fmt.Println("Invalid value for", label+":", val)
			return
		}
		if err := s.SetPlain(key, val); err != nil {
			fmt.Println("Failed to set", label+":", err)
		} else {
			fmt.Println(label, "set to", map[bool]string{true: "(default)", false: val}[val == ""])
		}
	}
	ips := func(v string) bool {
		for _, a := range strings.Split(v, ",") {
			if stdnet.ParseIP(strings.TrimSpace(a)) == nil {
				return false
			}
		}
		return true
	}
	set("clusterListen", clusterListen, "Server-network listen address", ips)
	set("tunnelEndpoint", tunnelEndpoint, "Public IPv4 for private tunnels", func(v string) bool {
		ip := stdnet.ParseIP(v)
		return ip != nil && ip.To4() != nil
	})
}

func updateCert(publicKey string, privateKey string) {
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		fmt.Println(err)
		return
	}

	if (privateKey != "" && publicKey != "") || (privateKey == "" && publicKey == "") {
		settingService := service.SettingService{}
		err = settingService.SetCertFile(publicKey)
		if err != nil {
			fmt.Println("set certificate public key failed:", err)
		} else {
			fmt.Println("set certificate public key success")
		}

		err = settingService.SetKeyFile(privateKey)
		if err != nil {
			fmt.Println("set certificate private key failed:", err)
		} else {
			fmt.Println("set certificate private key success")
		}
	} else {
		fmt.Println("both public and private key should be entered.")
	}
}

func getPanelURI() {
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		fmt.Println(err)
		return
	}

	settingService := service.SettingService{}

	Port, _ := settingService.GetPort()
	BasePath, _ := settingService.GetBasePath()
	Listen, _ := settingService.GetListen()
	Domain, _ := settingService.GetWebDomain()
	KeyFile, _ := settingService.GetKeyFile()
	CertFile, _ := settingService.GetCertFile()

	TLS := false
	if KeyFile != "" && CertFile != "" {
		TLS = true
	}

	Proto := ""
	if TLS {
		Proto = "https://"
	} else {
		Proto = "http://"
	}

	PortText := fmt.Sprintf(":%d", Port)
	if (Port == 443 && TLS) || (Port == 80 && !TLS) {
		PortText = ""
	}

	if len(Domain) > 0 {
		fmt.Println(Proto + Domain + PortText + BasePath)
		return
	}

	if len(Listen) > 0 {
		fmt.Println(Proto + Listen + PortText + BasePath)
		return
	}

	fmt.Println("Local address:")

	// get ip address
	netInterfaces, _ := net.Interfaces()
	for i := 0; i < len(netInterfaces); i++ {
		if len(netInterfaces[i].Flags) > 2 && netInterfaces[i].Flags[0] == "up" && netInterfaces[i].Flags[1] != "loopback" {
			addrs := netInterfaces[i].Addrs
			for _, address := range addrs {
				IP := strings.Split(address.Addr, "/")[0]
				if strings.Contains(address.Addr, ".") {
					fmt.Println(Proto + IP + PortText + BasePath)
				} else if address.Addr[0:6] != "fe80::" {
					fmt.Println(Proto + "[" + IP + "]" + PortText + BasePath)
				}
			}
		}
	}

	// where that site is blocked the answer never comes
	resp, err := (&http.Client{Timeout: 4 * time.Second}).Get("https://api.ipify.org?format=text")
	if err == nil {
		defer resp.Body.Close()
		ip, err := io.ReadAll(resp.Body)
		if err == nil {
			fmt.Printf("\nGlobal address:\n%s%s%s%s\n", Proto, ip, PortText, BasePath)
		}
	}
}

// move3x takes over from the 3x-ui on this server, or gives back to it.
func move3x(args []string) {
	what := ""
	if len(args) > 0 {
		what = args[0]
	}
	dir := filepath.Join(config.GetDBFolderPath(), "move-3x")
	logFile := filepath.Join(dir, "log.txt")
	if what == "log" {
		b, err := os.ReadFile(logFile)
		if err != nil {
			fmt.Println("There was no move yet.")
			return
		}
		fmt.Print(string(b))
		return
	}
	// whoever does this may be connected through the very server that stops for
	// a moment: the end of the terminal must not be the end of the move
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	out := io.Writer(os.Stdout)
	if f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		defer f.Close()
		fmt.Fprintln(f, "\n---", time.Now().Format("2006-01-02 15:04:05"), what)
		out = both{f, os.Stdout}
	}
	m := service.NewMove3x(out)
	m.Render = func(id, host, names string) ([]string, error) {
		links, _, err := sub.NewSubService(false, names).GetSubs(id, service.ShareHost(host))
		return links, err
	}
	fail := func(err error) {
		fmt.Fprintln(out, "Stopped:", err)
		os.Exit(1)
	}
	switch what {
	case "back":
		if err := m.Back(); err != nil {
			fail(err)
		}
	case "", "check", "yes":
		plan, err := m.Check()
		if err != nil {
			fail(err)
		}
		if what == "check" {
			fmt.Fprintln(out, "This was only a look; nothing was changed. To move: shabah move-3x")
			return
		}
		if what == "" {
			fmt.Print("Clients are cut off for some seconds. Move now? [y/N]: ")
			var a string
			_, _ = fmt.Scanln(&a)
			if a != "y" && a != "Y" {
				fmt.Println("Nothing was changed.")
				return
			}
		}
		signal.Ignore(os.Interrupt, syscall.SIGTERM, syscall.SIGTSTP) // no way out half way
		if err := m.Go(plan); err != nil {
			fail(err)
		}
		fmt.Fprintln(out, "Done. The panel has the address, name and password it had in 3x-ui.")
		fmt.Fprintln(out, "3x-ui is off but still here. To go back to it: shabah move-3x back")
	default:
		fmt.Println("shabah move-3x [check|back|log]")
	}
}

// both writes to the log first; the terminal may be gone.
type both struct{ file, term io.Writer }

func (b both) Write(p []byte) (int, error) {
	_, _ = b.file.Write(p)
	_, _ = b.term.Write(p)
	return len(p), nil
}

func migrateDb() {
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Migration done!")
}

func resetTwoFactorSetting() {
	err := database.InitDB(config.GetDBPath())
	if err != nil {
		fmt.Println("Failed to initialize database:", err)
		return
	}
	securityService := service.SecurityService{}
	if err := securityService.ResetTwoFactor(); err != nil {
		fmt.Println("Failed to turn off two-step verification:", err)
		return
	}
	passkeyService := service.PasskeyService{}
	if err := passkeyService.ResetPasskeys(); err != nil {
		fmt.Println("Failed to remove passkeys:", err)
		return
	}
	fmt.Println("Two-step verification is off and all passkeys were removed. Log in with username and password, then turn it on again in Panel Settings > Security.")
}

func main() {
	if len(os.Args) < 2 {
		runWebServer()
		return
	}

	var showVersion bool
	flag.BoolVar(&showVersion, "v", false, "show version")

	runCmd := flag.NewFlagSet("run", flag.ExitOnError)

	nodeCmd := flag.NewFlagSet("node", flag.ExitOnError)

	settingCmd := flag.NewFlagSet("setting", flag.ExitOnError)
	var port int
	var username string
	var password string
	var webBasePath string
	var webCertFile string
	var webKeyFile string
	var tgbottoken string
	var tgbotchatid string
	var enabletgbot bool
	var resetTwoFactor bool
	var listenIP string
	var subPort int
	var firewallMode, clusterListen, tunnelEndpoint string
	var tgbotRuntime string
	var tgbotproxy string
	var reset bool
	var show bool
	settingCmd.BoolVar(&reset, "reset", false, "Reset all settings")
	settingCmd.BoolVar(&show, "show", false, "Show current settings")
	settingCmd.IntVar(&port, "port", 0, "Set panel port")
	settingCmd.StringVar(&username, "username", "", "Set login username")
	settingCmd.StringVar(&password, "password", "", "Set login password")
	settingCmd.StringVar(&webBasePath, "webBasePath", "", "Set base path for Panel")
	settingCmd.StringVar(&webCertFile, "webCert", "", "Set path to public key file for panel")
	settingCmd.StringVar(&webKeyFile, "webCertKey", "", "Set path to private key file for panel")
	settingCmd.StringVar(&tgbottoken, "tgbottoken", "", "Set token for Telegram bot")
	settingCmd.StringVar(&tgbotRuntime, "tgbotRuntime", "", "Set telegram bot cron time")
	settingCmd.StringVar(&tgbotchatid, "tgbotchatid", "", "Set telegram bot chat id")
	settingCmd.StringVar(&tgbotproxy, "tgbotproxy", "", "Set proxy the telegram bot connects through, e.g. socks5://127.0.0.1:1080 ('none' clears it)")
	settingCmd.BoolVar(&enabletgbot, "enabletgbot", false, "Enable telegram bot notify")
	settingCmd.StringVar(&listenIP, "listenIP", "", "Address the panel listens on: 127.0.0.1 for SSH-tunnel or reverse-proxy access, 0.0.0.0 for every address")
	settingCmd.IntVar(&subPort, "subPort", 0, "Set subscription port")
	settingCmd.StringVar(&clusterListen, "clusterListen", "", "Addresses the server-network port listens on, comma separated (none = all)")
	settingCmd.StringVar(&tunnelEndpoint, "tunnelEndpoint", "", "This server's public IPv4 for private tunnels (none = detect)")
	settingCmd.StringVar(&firewallMode, "firewall", "", "Let Shabah open and close ufw ports for its inbounds: on or off")
	settingCmd.BoolVar(&resetTwoFactor, "resetTwoFactor", false, "Turn off two-step verification and remove all passkeys (use if your phone is lost)")

	oldUsage := flag.Usage
	flag.Usage = func() {
		oldUsage()
		fmt.Println()
		fmt.Println("Commands:")
		fmt.Println("    run            Run web panel")
		fmt.Println("    uri            Show panel URI")
		fmt.Println("    migrate        Migrate form other/old x-ui")
		fmt.Println("    move-3x        Take over from the 3x-ui on this server (check, back, log)")
		fmt.Println("    setting        Set settings")
	}

	flag.Parse()
	if showVersion {
		fmt.Println(config.GetVersion())
		return
	}

	switch os.Args[1] {
	case "run":
		err := runCmd.Parse(os.Args[2:])
		if err != nil {
			fmt.Println(err)
			return
		}
		runWebServer()
	case "uri":
		getPanelURI()
	case "node":
		_ = nodeCmd.Parse(os.Args[2:])
		nodeCommand(nodeCmd.Args())
	case "migrate":
		migrateDb()
	case "move-3x":
		move3x(os.Args[2:])
	case "setting":
		err := settingCmd.Parse(os.Args[2:])
		if err != nil {
			fmt.Println(err)
			return
		}
		if reset {
			resetSetting()
		} else {
			updateSetting(port, username, password, webBasePath)
		}
		if show {
			showSetting(show)
		}
		if (tgbottoken != "") || (tgbotchatid != "") || (tgbotRuntime != "") || (tgbotproxy != "") {
			updateTgbotSetting(tgbottoken, tgbotchatid, tgbotRuntime, tgbotproxy)
		}
		if enabletgbot {
			updateTgbotEnableSts(enabletgbot)
		}
		if resetTwoFactor {
			resetTwoFactorSetting()
		}
		if listenIP != "" {
			updateListen(listenIP)
		}
		if subPort > 0 || firewallMode != "" || clusterListen != "" || tunnelEndpoint != "" {
			updateMisc(subPort, firewallMode, clusterListen, tunnelEndpoint)
		}
	case "cert":
		err := settingCmd.Parse(os.Args[2:])
		if err != nil {
			fmt.Println(err)
			return
		}
		if reset {
			updateCert("", "")
		} else {
			updateCert(webCertFile, webKeyFile)
		}

	default:
		fmt.Println("Invalid subcommands")
		fmt.Println()
		runCmd.Usage()
		fmt.Println()
		settingCmd.Usage()
	}
}
