package daemon

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"netwatch/internal/api"
	"netwatch/internal/app"
	"netwatch/internal/auth"
	"netwatch/internal/buildinfo"
	"netwatch/internal/clock"
	"netwatch/internal/probe"
	"netwatch/internal/proxytrust"
	"netwatch/internal/schedule"
	"netwatch/internal/spool"
	"netwatch/internal/store"
	"netwatch/internal/tlsutil"
)

// Run starts the collector daemon and stops it on SIGINT or SIGTERM.
// It returns the process exit code.
func Run(args []string) int {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	return run(ctx, args, os.Stderr)
}

// options holds the daemon flags.
type options struct {
	dataDir, httpAddr, sockPath, pgDSN, spoolDir string
	workers                                      int
	spoolCap                                     int64
	requireAuth, tlsSelfSigned                   bool
	tlsCert, tlsKey                              string
	acmeDomain, acmeEmail, acmeCache             string
	trustedProxies                               string
}

// newFlagSet defines the daemon flags. Tests use it to check the documented command lines.
func newFlagSet(errOut io.Writer) (*flag.FlagSet, *options) {
	o := &options{}
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.StringVar(&o.dataDir, "data-dir", defaultDataDir(), "state directory (default: $NETWATCH_DATA or ~/.local/share/netwatch)")
	fs.StringVar(&o.httpAddr, "http", buildinfo.DefaultHTTPAddr, "HTTP/HTTPS listen address")
	fs.StringVar(&o.sockPath, "sock", "", "Unix socket path (default: <data-dir>/netwatch.sock)")
	fs.IntVar(&o.workers, "workers", 64, "max concurrent probes")
	fs.StringVar(&o.pgDSN, "pg-dsn", "", "PostgreSQL DSN (empty = SQLite under data-dir)")
	fs.StringVar(&o.spoolDir, "spool-dir", "", "spool directory (default: <data-dir>/spool)")
	fs.Int64Var(&o.spoolCap, "spool-capacity", 4<<30, "spool capacity in bytes")
	fs.BoolVar(&o.requireAuth, "require-auth", false, "require API tokens even on loopback HTTP")
	fs.StringVar(&o.tlsCert, "tls-cert", "", "TLS certificate PEM (with --tls-key)")
	fs.StringVar(&o.tlsKey, "tls-key", "", "TLS private key PEM")
	fs.BoolVar(&o.tlsSelfSigned, "tls-self-signed", false, "generate/persist self-signed cert under data-dir/tls")
	fs.StringVar(&o.acmeDomain, "acme-domain", "", "enable ACME (Let's Encrypt) for this hostname")
	fs.StringVar(&o.acmeEmail, "acme-email", "", "ACME registration email")
	fs.StringVar(&o.acmeCache, "acme-cache", "", "ACME cache dir (default: <data-dir>/acme)")
	fs.StringVar(&o.trustedProxies, "trusted-proxies", "", "comma-separated CIDRs allowed to set X-Forwarded-* (reverse-proxy termination)")
	fs.SetOutput(errOut)
	return fs, o
}

// readHeaderTimeout is how long a client may take to send its request headers.
// Without a limit, a client that never finishes them holds a connection for good.
var readHeaderTimeout = 10 * time.Second

// idleTimeout is how long a connection may stay open between two requests.
const idleTimeout = 2 * time.Minute

// retentionLimit bounds the hourly clean-up. The first one after a long stop has
// much to delete.
const retentionLimit = 30 * time.Minute

// minutely is the time between two looks at the notices and the maintenance
// windows. Tests make it short.
var minutely = time.Minute

// listening, when set, is called once both listeners are open. Tests use it.
var listening func(httpAddr, sock string)

func run(parent context.Context, args []string, errOut io.Writer) int {
	fs, o := newFlagSet(errOut)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	log := slog.New(slog.NewJSONHandler(errOut, &slog.HandlerOptions{Level: slog.LevelInfo}))

	// Check the flags before anything opens or starts.
	if fs.NArg() > 0 {
		log.Error("unexpected argument", "arg", fs.Arg(0))
		return 2
	}
	if o.workers < 1 {
		log.Error("--workers must be >= 1", "workers", o.workers)
		return 2
	}
	if o.spoolCap <= 0 {
		log.Error("--spool-capacity must be > 0", "bytes", o.spoolCap)
		return 2
	}
	if (o.tlsCert == "") != (o.tlsKey == "") {
		log.Error("both --tls-cert and --tls-key are required")
		return 2
	}
	nets, err := proxytrust.ParseCIDRs(o.trustedProxies)
	if err != nil {
		log.Error("trusted-proxies", "err", err)
		return 2
	}

	if err := os.MkdirAll(o.dataDir, 0o750); err != nil {
		log.Error("data dir", "err", err)
		return 1
	}

	if !auth.IsLoopbackAddr(o.httpAddr) && !o.requireAuth {
		log.Warn("non-loopback HTTP bind: remote clients need a Bearer token once any token exists; use --require-auth to require tokens immediately",
			"http", o.httpAddr)
	}

	var st store.Store
	if o.pgDSN != "" {
		// Say it first: the open can wait for a lock, or take long after an upgrade.
		log.Info("opening the database", "backend", "postgres")
		st, err = store.OpenPostgres(parent, o.pgDSN)
	} else {
		dbPath := filepath.Join(o.dataDir, "netwatch.db")
		log.Info("opening the database", "backend", "sqlite", "path", dbPath)
		st, err = store.OpenSQLite(dbPath)
	}
	if err != nil {
		log.Error("the database does not open", "err", err)
		return 1
	}
	defer st.Close()

	if _, err := st.EnsureRootGroup(parent); err != nil {
		log.Error("root group", "err", err)
		return 1
	}

	spoolDir := o.spoolDir
	if spoolDir == "" {
		spoolDir = filepath.Join(o.dataDir, "spool")
	}
	sp, err := spool.Open(spoolDir, &spool.Options{Capacity: o.spoolCap})
	if err != nil {
		log.Error("spool", "err", err)
		return 1
	}
	defer func() {
		if err := sp.Close(); err != nil {
			log.Warn("spool close", "err", err)
		}
	}()

	reg := probe.NewRegistry(
		probe.NewHTTPProbe(), probe.NewICMPProbe(), probe.NewTCPProbe(),
		probe.NewTLSProbe(), probe.NewDNSProbe(), probe.NewSSHProbe(), probe.NewSNMPProbe(),
	)
	sched := schedule.New(st, sp, reg, clock.NewReal(), o.workers, log)
	svc := &app.Service{Store: st, Spool: sp, Scheduler: sched, RequireAuth: o.requireAuth}
	sched.OnStateChange = svc.HandleStateChange

	apiSrv := api.New(svc)
	apiSrv.Log = log
	handler := apiSrv.Handler()
	if len(nets) > 0 {
		handler = (&proxytrust.Trust{Nets: nets}).Middleware(handler)
		log.Info("trusted proxies enabled", "cidrs", o.trustedProxies)
	}

	httpSrv := &http.Server{Addr: o.httpAddr, Handler: handler, ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
	tlsMode := "off"
	var tlsCfg *tls.Config

	switch {
	case o.acmeDomain != "":
		cache := o.acmeCache
		if cache == "" {
			cache = filepath.Join(o.dataDir, "acme")
		}
		m := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(o.acmeDomain),
			Cache:      autocert.DirCache(cache),
			Email:      o.acmeEmail,
		}
		tlsCfg = m.TLSConfig()
		tlsMode = "acme:" + o.acmeDomain
		// Prefer :443 when ACME is on and default loopback was left unchanged.
		if o.httpAddr == buildinfo.DefaultHTTPAddr {
			o.httpAddr = ":443"
			httpSrv.Addr = o.httpAddr
		}
	case o.tlsSelfSigned:
		cert, key, err := tlsutil.EnsureSelfSigned(filepath.Join(o.dataDir, "tls"), "netwatch.local")
		if err != nil {
			log.Error("self-signed tls", "err", err)
			return 1
		}
		tlsCfg, err = tlsutil.LoadServerTLS(cert, key)
		if err != nil {
			log.Error("load self-signed", "err", err)
			return 1
		}
		tlsMode = "self-signed"
	case o.tlsCert != "":
		tlsCfg, err = tlsutil.LoadServerTLS(o.tlsCert, o.tlsKey)
		if err != nil {
			log.Error("tls cert", "err", err)
			return 1
		}
		tlsMode = "files"
	}
	if tlsCfg != nil {
		httpSrv.TLSConfig = tlsCfg
	}

	ln, err := net.Listen("tcp", o.httpAddr)
	if err != nil {
		log.Error("listen", "err", err)
		return 1
	}
	defer ln.Close()

	sock := o.sockPath
	if sock == "" {
		sock = filepath.Join(o.dataDir, "netwatch.sock")
	}
	if err := clearStaleSocket(sock); err != nil {
		log.Error("unix socket", "err", err)
		return 1
	}
	uln, err := listenUnix(sock)
	if err != nil {
		log.Error("unix listen", "err", err)
		return 1
	}
	defer uln.Close()
	defer os.Remove(sock)
	unixSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if auth.SameUser(c) {
				return auth.WithPeerCred(ctx)
			}
			return ctx
		},
	}

	// Start the work only once both listeners are open, so an early
	// return above leaves nothing running.
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if last, unclean := sp.Unclean(); unclean || sp.Truncated() > 0 {
		log.Warn("the last run did not stop cleanly", "last_write", last, "bytes_cut", sp.Truncated())
		if err := svc.ReportUncleanStop(ctx, last, sp.Truncated()); err != nil {
			log.Warn("unclean stop not reported", "err", err)
		}
	}
	if err := sp.MarkRunning(); err != nil {
		log.Warn("the next start cannot tell if this run stops cleanly", "err", err)
	}
	sched.Start(ctx)
	// Each job has a loop of its own, so that none waits for another one: a
	// notice must not wait for the clean-up. The end of ctx ends a job too.
	var jobs sync.WaitGroup
	every := func(d time.Duration, name string, job func(context.Context) error) {
		jobs.Go(func() {
			t := time.NewTicker(d)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
				if err := job(ctx); err != nil && ctx.Err() == nil {
					log.Warn(name, "err", err)
				}
			}
		})
	}
	every(minutely, "maintenance expiry", func(ctx context.Context) error {
		ids, err := svc.ExpireMaintenance(ctx)
		if len(ids) > 0 {
			log.Info("cleared expired maintenance", "count", len(ids))
		}
		return err
	})
	every(minutely, "notices", func(ctx context.Context) error { return svc.DrainOutbox(ctx, apiSrv.Notifiers) })
	every(time.Hour, "retention", func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, retentionLimit)
		defer cancel()
		return svc.RunRetention(ctx)
	})

	log.Info("daemon listening",
		"http", ln.Addr().String(), "tls", tlsMode, "sock", sock, "data", o.dataDir, "spool", spoolDir, "version", buildinfo.Version)

	errCh := make(chan error, 2)
	go func() {
		if tlsCfg != nil {
			errCh <- httpSrv.ServeTLS(ln, "", "")
			return
		}
		errCh <- httpSrv.Serve(ln)
	}()
	go func() { errCh <- unixSrv.Serve(uln) }()
	if listening != nil {
		listening(ln.Addr().String(), sock)
	}

	code := 0
	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("serve", "err", err)
			code = 1
		}
	}
	// Stop in order: the checks and the jobs, or a check that a client waits for
	// would hold up the listeners, and then the listeners. The deferred closes of
	// the spool, which syncs it, and of the store run last.
	cancel()
	shutdownCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
	defer c()
	apiSrv.EndStreams() // Shutdown waits for open requests, and a stream has no end of its own
	_ = httpSrv.Shutdown(shutdownCtx)
	_ = unixSrv.Shutdown(shutdownCtx)
	jobs.Wait()
	sched.Stop()
	return code
}

// clearStaleSocket removes a socket file that no daemon serves. It refuses
// to remove a file that is not a socket, or a socket that another process
// still accepts connections on.
func clearStaleSocket(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket; not removing it", path)
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		_ = c.Close()
		return fmt.Errorf("%s is in use by another process (is a daemon already running?)", path)
	}
	return os.Remove(path)
}

// listenUnix opens a socket that has mode 0660 from its first moment at path.
// It makes the socket in a directory that only this user can enter, and moves it.
func listenUnix(path string) (net.Listener, error) {
	// The names are short: Linux takes 107 bytes for the path of a socket, and
	// this one must fit wherever netwatch.sock does.
	dir, err := os.MkdirTemp(filepath.Dir(path), ".")
	if err != nil {
		return nil, err
	}
	defer os.Remove(dir) // empty by then: the socket has moved, or is gone
	tmp := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", tmp)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(tmp, 0o660); err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

func defaultDataDir() string {
	if d := os.Getenv("NETWATCH_DATA"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "netwatch-data")
	}
	return filepath.Join(home, ".local", "share", "netwatch")
}
