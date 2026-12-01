package application

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	_ "net/http/pprof"
	"os"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/constants"
	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/activity"
	"github.com/cloudreve/Cloudreve/v4/pkg/alerts"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/checksums"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/connected"
	"github.com/cloudreve/Cloudreve/v4/pkg/crontab"
	"github.com/cloudreve/Cloudreve/v4/pkg/email"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/driver/onedrive"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/workflows"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/cloudreve/Cloudreve/v4/routers"
	fylvosvc "github.com/cloudreve/Cloudreve/v4/service/fylvo"
	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"
)

type Server interface {
	// Start starts the Cloudreve server.
	Start() error
	PrintBanner()
	Close()
}

// NewServer constructs a new Cloudreve server instance with given dependency.
func NewServer(dep dependency.Dep) Server {
	return &server{
		dep:    dep,
		logger: dep.Logger(),
		config: dep.ConfigProvider(),
	}
}

type server struct {
	dep         dependency.Dep
	logger      logging.Logger
	dbClient    *ent.Client
	config      conf.ConfigProvider
	server      *http.Server
	pprofServer *http.Server
	kv          cache.Driver
	mailQueue   email.Driver
	// Fylvo: kept to stop them in order at shutdown.
	cron     *cron.Cron
	activity *activity.Recorder
	// stopThumbPregen ends the background thumbnail maker, which closes thumbPregenDone (Fylvo).
	stopThumbPregen context.CancelFunc
	thumbPregenDone <-chan struct{}
	// stopLocalSearch ends the indexing of the search, which closes localSearchDone (Fylvo).
	stopLocalSearch context.CancelFunc
	localSearchDone <-chan struct{}
	gate            *gate
	stopChecksums   context.CancelFunc
	checksumsDone   <-chan struct{}
	stopAlerts      context.CancelFunc
	alertsDone      <-chan struct{}
}

func (s *server) PrintBanner() {
	fmt.Print(`
 Fylvo ` + constants.FylvoVersion + `  Commit #` + constants.LastCommit + `
================================================

`)
}

func (s *server) Start() error {
	// Debug is off, switch to production mode
	if !s.config.System().Debug {
		gin.SetMode(gin.ReleaseMode)
	}

	// Fylvo: the address is open before the database is migrated, see gate.
	serve, err := s.listen()
	if err != nil {
		return err
	}
	served := make(chan error, 1)
	go func() { served <- serve() }()

	// Fylvo: before the cache, reading its file deletes it. A database that is refused leaves both.
	s.dbClient = s.dep.DBClient()
	s.kv = s.dep.KV()
	// delete all cached settings
	_ = s.kv.Delete(setting.KvSettingPrefix)
	if memKv, ok := s.kv.(*cache.MemoStore); ok {
		memKv.GarbageCollect(s.logger)
	}

	// TODO: make sure redis is connected in dep before user traffic.
	// TODO: make sure all dep is initialized before server start.
	s.dep.LockSystem()
	// Fylvo: the activity log writer, before any request can record.
	s.activity = activity.Start(inventory.NewActivityClient(s.dbClient), s.logger)

	// Initialize OneDrive credentials
	credentials, err := onedrive.RetrieveOneDriveCredentials(context.Background(), s.dep.StoragePolicyClient())
	if err != nil {
		return fmt.Errorf("faield to retrieve OneDrive credentials for CredManager: %w", err)
	}
	if err := s.dep.CredManager().Upsert(context.Background(), credentials...); err != nil {
		return fmt.Errorf("failed to upsert OneDrive credentials to CredManager: %w", err)
	}
	crontab.Register(setting.CronTypeOauthCredRefresh, func(ctx context.Context) {
		dep := dependency.FromContext(ctx)
		cred := dep.CredManager()
		cred.RefreshAll(ctx)
	})

	// Initialize email queue before user traffic starts.
	_ = s.dep.EmailClient(context.Background())

	// Fylvo: archive tasks that finished before they forgot their passwords at the end.
	if err := workflows.ForgetArchiveSecrets(context.Background(), s.dep.DBClient()); err != nil {
		s.logger.Warning("Failed to clear the passwords of finished archive tasks: %s", err)
	}

	// Fylvo: messages to the admins when the server needs help.
	alertsCtx, stopAlerts := context.WithCancel(context.Background())
	s.stopAlerts = stopAlerts
	s.alertsDone = alerts.Start(alertsCtx, s.dep)

	// Start all queues
	s.dep.MediaMetaQueue(context.Background()).Start()
	s.dep.EntityRecycleQueue(context.Background()).Start()
	s.dep.IoIntenseQueue(context.Background()).Start()
	s.dep.RemoteDownloadQueue(context.Background()).Start()

	// Start cron jobs
	c, err := crontab.NewCron(context.Background(), s.dep)
	if err != nil {
		return err
	}
	c.Start()
	s.cron = c

	// Fylvo: what is kept of previews of connected storages is tidied up now, not
	// when the first one is asked for: leftovers of a crash, of connections that
	// ended meanwhile, and of a cache that was switched off.
	go connected.For(s.dep).TidyThumbnails()

	// Fylvo: thumbnails made ahead of time.
	pregenCtx, stopPregen := context.WithCancel(context.Background())
	s.stopThumbPregen = stopPregen
	s.thumbPregenDone = manager.StartThumbPregen(pregenCtx, s.dep)

	// Fylvo: the index of the search without other services.
	searchCtx, stopSearch := context.WithCancel(context.Background())
	s.stopLocalSearch = stopSearch
	s.localSearchDone = manager.StartLocalSearch(searchCtx, s.dep)

	// Fylvo: checksums of files, off by default.
	checksumsCtx, stopChecksums := context.WithCancel(context.Background())
	s.stopChecksums = stopChecksums
	s.checksumsDone = checksums.Start(checksumsCtx, s.dep)

	// Start node pool
	if _, err := s.dep.NodePool(context.Background()); err != nil {
		return err
	}
	s.dep.ThumbQueue(context.Background()).Start()

	api := routers.InitRouter(s.dep)
	api.TrustedPlatform = s.config.System().ProxyHeader

	// Start pprof server if configured
	if pprofAddr := s.config.System().Pprof; pprofAddr != "" {
		s.pprofServer = &http.Server{
			Addr:    pprofAddr,
			Handler: http.DefaultServeMux,
		}
		go func() {
			s.logger.Info("pprof server listening on %q", pprofAddr)
			if err := s.pprofServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.logger.Error("pprof server error: %s", err)
			}
		}()
	}

	// Fylvo: from now on requests are answered by the server itself.
	s.gate.open(api)
	s.logger.Info("Server is ready.")
	return <-served
}

// listen opens the address of the configuration (Fylvo: before the rest is started, see gate)
// and returns what serves it.
func (s *server) listen() (func() error, error) {
	s.gate = &gate{health: newHealth(s.checkHealth)}
	s.server = &http.Server{Handler: s.gate}
	address, scheme := s.config.System().Listen, "http"
	open := func() (net.Listener, error) { return net.Listen("tcp", address) }
	serve := s.server.Serve
	if s.config.SSL().CertPath != "" {
		address, scheme = s.config.SSL().Listen, "https"
		serve = func(listener net.Listener) error {
			return s.server.ServeTLS(listener, s.config.SSL().CertPath, s.config.SSL().KeyPath)
		}
	} else if s.config.Unix().Listen != "" {
		address = s.config.Unix().Listen
		// delete socket file before listening
		if _, err := os.Stat(address); err == nil {
			if err = os.Remove(address); err != nil {
				return nil, fmt.Errorf("failed to delete socket file %q: %w", address, err)
			}
		}
		open = s.listenUnix
		serve = func(listener net.Listener) error {
			defer os.Remove(address)
			return s.server.Serve(listener)
		}
	}

	s.logger.Info("Listening to %q", address)
	listener, err := open()
	if err != nil {
		return nil, fmt.Errorf("failed to listen to %q: %w", address, err)
	}
	writeHealthAddress(scheme, listener)
	return func() error {
		defer listener.Close()
		if err := serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("failed to listen to %q: %w", address, err)
		}
		return nil
	}, nil
}

// checkHealth reads from the database and looks whether the data folder can be written (Fylvo).
func (s *server) checkHealth(ctx context.Context) error {
	if s.dbClient != nil {
		if _, err := s.dbClient.Setting.Query().Exist(ctx); err != nil {
			return err
		}
	}
	return writable(util.DataPath("."))
}

func (s *server) Close() {
	ctx := context.Background()
	if conf.SystemConfig.GracePeriod != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(s.config.System().GracePeriod)*time.Second)
		defer cancel()
	}

	if s.stopAlerts != nil {
		s.stopAlerts()
		// Not for long: a data folder that does not answer holds up its checks.
		select {
		case <-s.alertsDone:
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	s.dep.EventHub().Close()
	if s.stopThumbPregen != nil {
		s.stopThumbPregen()
		select {
		case <-s.thumbPregenDone:
		case <-ctx.Done():
		}
	}

	if s.stopLocalSearch != nil {
		s.stopLocalSearch()
		// It ends at once, and nothing is lost if it does not.
		select {
		case <-s.localSearchDone:
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			s.logger.Warning("The indexing did not stop in time.")
		}
	}

	if s.stopChecksums != nil {
		s.stopChecksums()
		// It ends at once, and nothing is lost if it does not.
		select {
		case <-s.checksumsDone:
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			s.logger.Warning("The checksums did not stop in time.")
		}
	}

	fylvosvc.StopSpace()

	// Shutdown http server
	if s.server != nil {
		err := s.server.Shutdown(ctx)
		if err != nil {
			s.logger.Error("Failed to shutdown server: %s", err)
		}
	}

	// Shutdown pprof server
	if s.pprofServer != nil {
		if err := s.pprofServer.Shutdown(ctx); err != nil {
			s.logger.Error("Failed to shutdown pprof server: %s", err)
		}
	}

	// Fylvo: stop the cron jobs and wait for running ones, they still write.
	if s.cron != nil {
		select {
		case <-s.cron.Stop().Done():
		case <-ctx.Done():
			s.logger.Warning("Cron jobs did not stop in time.")
		}
	}

	if s.kv != nil {
		if err := s.kv.Persist(util.DataPath(cache.DefaultCacheFile)); err != nil {
			s.logger.Warning("Failed to persist cache: %s", err)
		}
	}

	if err := s.dep.Shutdown(ctx); err != nil {
		s.logger.Warning("Failed to shutdown dependency manager: %s", err)
	}

	// Fylvo: write the rest of the activity log, then close the database last (it used to be
	// closed first, while requests and tasks could still run).
	// A limit of its own: the grace period may be used up by now, and the writer needs
	// moments only.
	activityCtx, cancelActivity := context.WithTimeout(context.Background(), 5*time.Second)
	s.activity.CloseWithin(activityCtx)
	cancelActivity()
	if s.dbClient != nil {
		s.logger.Info("Shutting down database connection...")
		if err := s.dbClient.Close(); err != nil {
			s.logger.Error("Failed to close database connection: %s", err)
		}
	}
}

func (s *server) listenUnix() (net.Listener, error) {
	listener, err := net.Listen("unix", s.config.Unix().Listen)
	if err != nil {
		return nil, err
	}

	if conf.UnixConfig.Perm > 0 {
		err = os.Chmod(conf.UnixConfig.Listen, os.FileMode(s.config.Unix().Perm))
		if err != nil {
			s.logger.Warning(
				"Failed to set permission to %q for socket file %q: %s",
				s.config.Unix().Perm,
				s.config.Unix().Listen,
				err,
			)
		}
	}

	return listener, nil
}
