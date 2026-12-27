package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"embed"
	"encoding/hex"
	"html/template"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/iplimit"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/common"
	"github.com/alireza0/x-ui/util/cronspec"
	"github.com/alireza0/x-ui/web/controller"
	"github.com/alireza0/x-ui/web/job"
	"github.com/alireza0/x-ui/web/locale"
	"github.com/alireza0/x-ui/web/middleware"
	"github.com/alireza0/x-ui/web/network"
	"github.com/alireza0/x-ui/web/service"
	"github.com/alireza0/x-ui/web/session"

	"github.com/gin-contrib/gzip"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"
)

//go:embed assets/*
var assetsFS embed.FS

//go:embed html/*
var htmlFS embed.FS

//go:embed translation/*
var i18nFS embed.FS

//go:embed api/openapi.json
var openAPIFS embed.FS

var startTime = time.Now()

type Server struct {
	httpServer *http.Server
	listener   net.Listener

	index  *controller.IndexController
	server *controller.ServerController
	xui    *controller.XUIController
	api    *controller.APIController

	ipLimitFw      iplimit.Firewall
	xrayService    service.XrayService
	settingService service.SettingService
	tgbotService   service.Tgbot

	cron *cron.Cron

	ctx    context.Context
	cancel context.CancelFunc
}

func NewServer() *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		ctx:    ctx,
		cancel: cancel,
	}
}

func (s *Server) getHtmlFiles() ([]string, error) {
	files := make([]string, 0)
	dir, _ := os.Getwd()
	err := fs.WalkDir(os.DirFS(dir), "web/html", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func (s *Server) getHtmlTemplate(funcMap template.FuncMap) (*template.Template, error) {
	t := template.New("").Funcs(funcMap)
	err := fs.WalkDir(htmlFS, "html", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			newT, err := t.ParseFS(htmlFS, path+"/*.html")
			if err != nil {
				// Directories that hold no templates of their own are expected;
				// anything else is a broken template and must not be swallowed,
				// or the panel starts up and only fails once a page is served.
				if strings.Contains(err.Error(), "pattern matches no files") {
					return nil
				}
				return err
			}
			t = newT
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return t, nil
}

// renderPages makes every page in every language once. The templates are not
// needed afterwards.
func (s *Server) renderPages(basePath string, values gin.H) (*controller.PageSet, error) {
	langs := locale.Languages()
	sets := map[string]*template.Template{}
	for _, lang := range langs {
		t, err := s.getHtmlTemplate(template.FuncMap{"i18n": locale.Translator(lang)})
		if err != nil {
			return nil, err
		}
		sets[lang] = t
	}
	return controller.NewPageSet(langs, basePath, values, func(lang string, p controller.PageInfo, v gin.H) ([]byte, error) {
		var out bytes.Buffer
		err := sets[lang].ExecuteTemplate(&out, p.File, v)
		return out.Bytes(), err
	}, gzipBytes)
}

// assetVersion changes with every release, so browsers fetch new files, but
// tells a stranger on the login page nothing about which release is running.
func assetVersion(secret []byte, version string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("assets " + version))
	return hex.EncodeToString(mac.Sum(nil)[:6])
}

// oldCookie is the name of the login cookie before 1.10.3.
const oldCookie = "shabah"

// keepOldLogin moves a login made before the cookie got its new name, so that an
// update does not log anybody out.
func keepOldLogin(store sessions.Store, basePath string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, err := c.Request.Cookie(oldCookie); err == nil {
			if old, err := store.Get(c.Request, oldCookie); err == nil && !session.IsLogin(c) {
				if user, ok := old.Values["LOGIN_USER"].(model.User); ok {
					_ = session.SetLoginUser(c, &user)
				}
			}
			http.SetCookie(c.Writer, &http.Cookie{Name: oldCookie, Path: basePath, MaxAge: -1, HttpOnly: true})
		}
		c.Next()
	}
}

func (s *Server) initRouter() (*gin.Engine, error) {
	if config.IsDebug() {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.DefaultWriter = io.Discard
		gin.DefaultErrorWriter = io.Discard
		gin.SetMode(gin.ReleaseMode)
	}

	engine := gin.Default()
	engine.Use(watchStuck(stuckAfter, stuckFile()))

	webDomain, err := s.settingService.GetWebDomain()
	if err != nil {
		return nil, err
	}

	if webDomain != "" {
		engine.Use(middleware.DomainValidatorMiddleware(webDomain))
	}

	secret, err := s.settingService.GetSecret()
	if err != nil {
		return nil, err
	}

	basePath, err := s.settingService.GetBasePath()
	if err != nil {
		return nil, err
	}

	sessionMaxAge, err := s.settingService.GetSessionMaxAge()
	if err != nil {
		return nil, err
	}
	// Assets are served pre-compressed by serveAssets, so exclude them from the
	// on-the-fly gzip middleware to avoid recompressing them on every request.
	// Finished pages come compressed as well.
	var pages *controller.PageSet
	compress := gzip.Gzip(gzip.DefaultCompression, gzip.WithExcludedPaths([]string{basePath + "xui/API/", basePath + "assets/", basePath + "xui/live"}))
	engine.Use(func(c *gin.Context) {
		c.Set("pages", pages)
		if sub, ok := strings.CutPrefix(c.Request.URL.Path, basePath); ok && c.Request.Method == http.MethodGet && pages.Has(sub) {
			started := time.Now()
			c.Next()
			if took := time.Since(started); took > 2*time.Second {
				logger.Infof("the page %q took %.1f s to send", sub, took.Seconds())
			}
			return
		}
		compress(c)
	})
	assetsBasePath := basePath + "assets/"

	store := cookie.NewStore(secret)
	sessionOptions := sessions.Options{
		Path:     basePath,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	if sessionMaxAge > 0 {
		sessionOptions.MaxAge = sessionMaxAge * 60
	}
	store.Options(sessionOptions)
	engine.Use(sessions.Sessions("session", store))
	engine.Use(keepOldLogin(store, basePath))
	engine.Use(middleware.SameOriginGuard(basePath))
	iplimitSupported := "true"
	if !s.ipLimitFw.Supported() {
		iplimitSupported = "false"
	}
	assetVer := assetVersion(secret, config.GetVersion())
	engine.Use(func(c *gin.Context) {
		c.Set("base_path", basePath)
		c.Set("asset_ver", assetVer)
		c.Set("iplimitSupported", iplimitSupported)
	})
	engine.Use(func(c *gin.Context) {
		uri := c.Request.RequestURI
		if strings.HasPrefix(uri, assetsBasePath) {
			c.Header("Cache-Control", "max-age=31536000")
		}
	})

	// init i18n
	err = locale.InitLocalizer(i18nFS, &s.settingService)
	if err != nil {
		return nil, err
	}

	// Apply locale middleware for i18n
	engine.Use(locale.LocalizerMiddleware())

	// set static files and template
	if config.IsDebug() {
		// for development
		files, err := s.getHtmlFiles()
		if err != nil {
			return nil, err
		}
		text := locale.Translator("en-US")
		engine.FuncMap["i18n"] = text
		engine.LoadHTMLFiles(files...)
	} else {
		// for production
		if pages, err = s.renderPages(basePath, gin.H{"asset_ver": assetVer, "iplimitSupported": iplimitSupported}); err != nil {
			return nil, err
		}
	}
	engine.GET(basePath+"assets/*filepath", serveAssets)

	g := engine.Group(basePath)

	s.index = controller.NewIndexController(g)
	s.server = controller.NewServerController(g)
	s.xui = controller.NewXUIController(g)
	s.api = controller.NewAPIController(g, s.server)
	if err := controller.ServeOpenAPI(g, openAPIFS); err != nil {
		return nil, err
	}

	engine.NoRoute(func(c *gin.Context) {
		// bookmarks from another x-ui: its pages are under panel/, and an empty
		// 404 looks like a broken panel
		if rest, ok := strings.CutPrefix(c.Request.URL.Path, basePath+"panel"); ok && c.Request.Method == http.MethodGet && (rest == "" || rest[0] == '/') {
			c.Redirect(http.StatusTemporaryRedirect, basePath)
			return
		}
		c.AbortWithStatus(http.StatusNotFound)
	})

	return engine, nil
}

func (s *Server) startTask() {
	service.DropOldPins()
	err := s.xrayService.RestartXray(true)
	if err != nil {
		logger.Warning("start xray failed:", err)
	}
	// Check whether xray is running every 30 seconds
	s.cron.AddJob("@every 30s", job.NewCheckXrayRunningJob())

	// Refresh the online-user cache, and enforce per-client IP limits with it
	// where the platform supports the firewall backend.
	s.cron.AddJob("@every 1s", cron.NewChain(cron.SkipIfStillRunning(cron.DiscardLogger)).Then(job.NewIpLimitJob()))
	s.cron.AddFunc("@every 6h", service.CleanupPeopleRecords)
	s.cron.AddFunc("@every 6h", service.CleanupReach)
	s.cron.AddFunc("@every 5m", service.LookForCore)
	service.StartSiteFilters(s.ctx)
	service.StartReach(s.ctx)
	s.cron.AddJob("@every 1m", cron.NewChain(cron.SkipIfStillRunning(cron.DiscardLogger)).Then(cron.FuncJob(service.WatchForNotices)))

	// Check if xray needs to be restarted
	s.cron.AddFunc("@every 10s", func() {
		if s.xrayService.IsNeedRestartAndSetFalse() {
			err := s.xrayService.RestartXray(false)
			if err != nil {
				logger.Error("restart xray failed:", err)
			}
		}
	})

	go func() {
		time.Sleep(time.Second * 5)
		// Statistics every 10 seconds, start the delay for 5 seconds for the first time, and staggered with the time to restart xray
		s.cron.AddJob("@every 10s", job.NewXrayTrafficJob())
	}()

	// Periodic reset of every client's traffic, when the admin configured one.
	if spec, err := s.settingService.GetGlobalReset(); err != nil {
		logger.Warning("get global reset schedule failed:", err)
	} else if schedule, err := cronspec.Parse(spec); err != nil {
		logger.Warning("global reset schedule ignored:", err)
	} else if schedule != nil {
		// The scheduler's own parser demands a seconds field, so hand it the
		// schedule already parsed rather than the admin's expression.
		s.cron.Schedule(schedule, job.NewResetTrafficJob(schedule))
		logger.Info("global traffic reset enabled, schedule: ", spec)
	}

	// Make a traffic condition every day, 8:30
	var entry cron.EntryID
	isTgbotenabled, err := s.settingService.GetTgbotenabled()
	if (err == nil) && (isTgbotenabled) {
		runtime, err := s.settingService.GetTgbotRuntime()
		if err != nil || runtime == "" {
			logger.Errorf("Add NewStatsNotifyJob error[%v], Runtime[%s] invalid, will run default", err, runtime)
			runtime = "@daily"
		}
		// The scheduler's own parser demands a seconds field, so hand it the
		// schedule already parsed to accept standard five-field crontab too.
		schedule, err := cronspec.Parse(runtime)
		if err != nil {
			logger.Warning("Add NewStatsNotifyJob error, will run default:", err)
			schedule, _ = cronspec.Parse("@daily")
		}
		if schedule != nil {
			logger.Infof("Tg notify enabled,run at %s", runtime)
			s.cron.Schedule(schedule, job.NewStatsNotifyJob())
		}

		// Check CPU load and alarm to TgBot if threshold passes
		cpuThreshold, err := s.settingService.GetTgCpu()
		if (err == nil) && (cpuThreshold > 0) {
			s.cron.AddJob("@every 10s", job.NewCheckCpuJob())
		}
	} else {
		s.cron.Remove(entry)
	}
}

func (s *Server) Start() (err error) {
	// This is an anonymous function, no function name
	defer func() {
		if err != nil {
			s.Stop()
		}
	}()

	s.ipLimitFw = iplimit.NewFirewall()
	if s.ipLimitFw.Supported() {
		if err := s.ipLimitFw.Init(); err != nil {
			logger.Error("init iplimit failed:", err)
		}
	}

	// open the ports of existing inbounds if ufw is active
	(&service.FirewallService{}).SyncAsync()

	// server network: accept joins/heartbeats (main panel) and report (node)
	if err := service.StartClusterServer(); err != nil {
		logger.Warning("server network: ", err)
	}
	service.StartNodeAgent()
	(&service.RelayService{}).ApplySelf()

	ipBlockAfterRemove, _ := s.settingService.GetIpBlockAfterRemove()
	if err := service.InitOnlineStore(s.ipLimitFw, ipBlockAfterRemove); err != nil {
		logger.Warning("init online store failed:", err)
	}

	loc, err := s.settingService.GetTimeLocation()
	if err != nil {
		return err
	}
	s.cron = cron.New(cron.WithLocation(loc), cron.WithSeconds())
	s.cron.Start()

	engine, err := s.initRouter()
	if err != nil {
		return err
	}

	certFile, err := s.settingService.GetCertFile()
	if err != nil {
		return err
	}
	keyFile, err := s.settingService.GetKeyFile()
	if err != nil {
		return err
	}
	listen, err := s.settingService.GetListen()
	if err != nil {
		return err
	}
	port, err := s.settingService.GetPort()
	if err != nil {
		return err
	}
	listenAddr := net.JoinHostPort(listen, strconv.Itoa(port))
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	if certFile != "" || keyFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err == nil {
			webDomain, err := s.settingService.GetWebDomain()
			if err != nil {
				return err
			}
			c := network.NewTLSConfig(cert, webDomain)
			listener = network.NewAutoHttpsListener(listener)
			listener = tls.NewListener(listener, c)
			logger.Info("Web server running HTTPS on", listener.Addr())
		} else {
			logger.Error("Error loading certificates:", err)
			logger.Info("Web server running HTTP on", listener.Addr())
		}
	} else {
		logger.Info("Web server running HTTP on", listener.Addr())
	}
	s.listener = listener

	s.httpServer = &http.Server{
		Handler:           engine,
		ReadHeaderTimeout: 20 * time.Second,
		IdleTimeout:       2 * time.Minute, // mobile networks forget quiet connections
	}

	go func() {
		s.httpServer.Serve(listener)
	}()

	s.startTask()
	service.StartUpdateWatch(s.ctx, func() bool { return answers(listen, port) })
	service.StartOnlineFile(s.ctx)

	isTgbotenabled, err := s.settingService.GetTgbotenabled()
	if (err == nil) && (isTgbotenabled) {
		tgBot := s.tgbotService.NewTgbot()
		go tgBot.Start(i18nFS)
	}

	return nil
}

// answers reports whether this panel's own web server serves pages.
func answers(listen string, port int) bool {
	if ip := net.ParseIP(listen); listen == "" || ip != nil && ip.IsUnspecified() {
		listen = "127.0.0.1"
	}
	c := &http.Client{Timeout: 5 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}, // itself
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get("http://" + net.JoinHostPort(listen, strconv.Itoa(port)) + "/")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode < 500
}

func (s *Server) Stop() error {
	s.cancel()
	service.StopNodeAgent()
	service.StopClusterServer()
	s.xrayService.StopXray()
	if s.ipLimitFw != nil {
		if err := s.ipLimitFw.Stop(); err != nil {
			logger.Warning("stop iplimit failed:", err)
		}
	}
	if s.cron != nil {
		s.cron.Stop()
	}
	if s.tgbotService.IsRunning() {
		s.tgbotService.Stop()
	}
	var err1 error
	var err2 error
	if s.httpServer != nil {
		err1 = s.httpServer.Shutdown(s.ctx)
	}
	if s.listener != nil {
		err2 = s.listener.Close()
	}
	return common.Combine(err1, err2)
}

func (s *Server) GetCtx() context.Context {
	return s.ctx
}

func (s *Server) GetCron() *cron.Cron {
	return s.cron
}

func (s *Server) RestartXray() error {
	return s.xrayService.RestartXray(true)
}
