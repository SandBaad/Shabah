package sub

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/web/middleware"
	"github.com/alireza0/x-ui/web/network"
	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
)

type Server struct {
	httpServer *http.Server
	listener   net.Listener

	sub            *SUBController
	settingService service.SettingService

	ctx    context.Context
	cancel context.CancelFunc

	reload sync.Mutex
}

func NewServer() *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		ctx:    ctx,
		cancel: cancel,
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

	subDomain, err := s.settingService.GetSubDomain()
	if err != nil {
		return nil, err
	}

	if subDomain != "" {
		engine.Use(middleware.DomainValidatorMiddleware(subDomain))
	}

	LinksPath, err := s.settingService.GetSubPath()
	if err != nil {
		return nil, err
	}

	JsonPath, err := s.settingService.GetSubJsonPath()
	if err != nil {
		return nil, err
	}

	Encrypt, err := s.settingService.GetSubEncrypt()
	if err != nil {
		return nil, err
	}

	ShowInfo, err := s.settingService.GetSubShowInfo()
	if err != nil {
		return nil, err
	}

	RemarkModel, err := s.settingService.GetRemarkModel()
	if err != nil {
		RemarkModel = "-ieo"
	}

	SubUpdates, err := s.settingService.GetSubUpdates()
	if err != nil {
		SubUpdates = "10"
	}

	SubJsonMux, err := s.settingService.GetSubJsonMux()
	if err != nil {
		SubJsonMux = ""
	}

	SubJsonRules, err := s.settingService.GetSubJsonRules()
	if err != nil {
		SubJsonRules = ""
	}

	g := engine.Group("/")

	s.sub = NewSUBController(
		g, LinksPath, JsonPath, Encrypt, ShowInfo, RemarkModel, SubUpdates,
		SubJsonMux, SubJsonRules, loadLook(&s.settingService))

	return engine, nil
}

func (s *Server) Start() (err error) {
	// This is an anonymous function, no function name
	defer func() {
		if err != nil {
			s.Stop()
		}
	}()

	subEnable, err := s.settingService.GetSubEnable()
	if err != nil {
		return err
	}
	if !subEnable || service.Slim() {
		return nil
	}

	engine, err := s.initRouter()
	if err != nil {
		return err
	}

	certFile, err := s.settingService.GetSubCertFile()
	if err != nil {
		return err
	}
	keyFile, err := s.settingService.GetSubKeyFile()
	if err != nil {
		return err
	}
	listen, err := s.settingService.GetSubListen()
	if err != nil {
		return err
	}
	port, err := s.settingService.GetSubPort()
	if err != nil {
		return err
	}

	subDomain, err := s.settingService.GetSubDomain()
	if err != nil {
		return err
	}
	var tlsConfig *tls.Config
	if certFile != "" || keyFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err == nil {
			tlsConfig = network.NewTLSConfig(cert, subDomain)
		} else {
			// HTTPS was asked for, so nothing goes out without it. A proxy on this
			// server, which has a certificate of its own, still gets its answers.
			logger.Error("the certificate of the subscriptions cannot be used, so they are served inside this server only: ", err)
			listen = "127.0.0.1"
		}
	}

	listener, err := net.Listen("tcp", net.JoinHostPort(listen, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	if tlsConfig != nil {
		listener = tls.NewListener(network.NewAutoHttpsListener(listener), tlsConfig)
		logger.Info("sub server run https on", listener.Addr())
	} else {
		logger.Info("sub server run http on", listener.Addr())
	}
	s.listener = listener

	s.httpServer = &http.Server{
		Handler:           engine,
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      90 * time.Second, // a subscription over a poor mobile network
		IdleTimeout:       2 * time.Minute,
	}

	go func(h *http.Server) {
		h.Serve(listener)
	}(s.httpServer)

	return nil
}

// Stop takes no new requests and lets those under way finish.
func (s *Server) Stop() error {
	defer s.cancel()
	return network.Drain(s.httpServer, s.listener)
}

// Reload starts the server again with the saved settings, or leaves it off.
func (s *Server) Reload() error {
	s.reload.Lock()
	defer s.reload.Unlock()
	if err := network.Drain(s.httpServer, s.listener); err != nil {
		logger.Warning("the subscription server, before it starts again: ", err)
	}
	s.httpServer, s.listener = nil, nil
	return s.Start()
}

func (s *Server) GetCtx() context.Context {
	return s.ctx
}
