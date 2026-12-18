package daemon

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"netwatch/internal/api"
	"netwatch/internal/app"
	"netwatch/internal/auth"
	"netwatch/internal/buildinfo"
	"netwatch/internal/clock"
	"netwatch/internal/domain"
	"netwatch/internal/notify"
	"netwatch/internal/probe"
	"netwatch/internal/proxytrust"
	"netwatch/internal/schedule"
	"netwatch/internal/spool"
	"netwatch/internal/store"
	"netwatch/internal/tlsutil"
)

// Run starts the collector daemon. Returns process exit code.
func Run(args []string) int {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultDataDir(), "state directory")
	httpAddr := fs.String("http", buildinfo.DefaultHTTPAddr, "HTTP/HTTPS listen address")
	sockPath := fs.String("sock", "", "Unix socket path (default: <data-dir>/netwatch.sock)")
	workers := fs.Int("workers", 64, "max concurrent probes")
	pgDSN := fs.String("pg-dsn", "", "PostgreSQL DSN (empty = SQLite under data-dir)")
	spoolDirFlag := fs.String("spool-dir", "", "spool directory (default: <data-dir>/spool)")
	spoolCap := fs.Int64("spool-capacity", 4<<30, "spool capacity in bytes (default 4GiB)")
	requireAuth := fs.Bool("require-auth", false, "require API tokens even on loopback HTTP")
	tlsCert := fs.String("tls-cert", "", "TLS certificate PEM (with --tls-key)")
	tlsKey := fs.String("tls-key", "", "TLS private key PEM")
	tlsSelfSigned := fs.Bool("tls-self-signed", false, "generate/persist self-signed cert under data-dir/tls")
	acmeDomain := fs.String("acme-domain", "", "enable ACME (Let's Encrypt) for this hostname")
	acmeEmail := fs.String("acme-email", "", "ACME registration email")
	acmeCache := fs.String("acme-cache", "", "ACME cache dir (default: <data-dir>/acme)")
	trustedProxies := fs.String("trusted-proxies", "", "comma-separated CIDRs allowed to set X-Forwarded-* (reverse-proxy termination)")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := os.MkdirAll(*dataDir, 0o750); err != nil {
		log.Error("data dir", "err", err)
		return 1
	}

	if !auth.IsLoopbackAddr(*httpAddr) && !*requireAuth {
		log.Warn("non-loopback HTTP bind: remote clients need a Bearer token once any token exists; use --require-auth to require tokens immediately",
			"http", *httpAddr)
	}

	var st store.Store
	var err error
	if *pgDSN != "" {
		st, err = store.OpenPostgres(*pgDSN)
		if err != nil {
			log.Error("postgres", "err", err)
			return 1
		}
		log.Info("store backend", "backend", "postgres")
	} else {
		dbPath := filepath.Join(*dataDir, "netwatch.db")
		st, err = store.OpenSQLite(dbPath)
		if err != nil {
			log.Error("sqlite", "err", err)
			return 1
		}
		log.Info("store backend", "backend", "sqlite", "path", dbPath)
	}
	defer st.Close()

	switch x := st.(type) {
	case *store.SQLite:
		if _, err := x.EnsureRootGroup(context.Background()); err != nil {
			log.Error("root group", "err", err)
			return 1
		}
	case *store.Postgres:
		if _, err := x.EnsureRootGroup(context.Background()); err != nil {
			log.Error("root group", "err", err)
			return 1
		}
	}

	spoolDir := *spoolDirFlag
	if spoolDir == "" {
		spoolDir = filepath.Join(*dataDir, "spool")
	}
	sp, err := spool.Open(spoolDir, &spool.Options{Capacity: *spoolCap})
	if err != nil {
		log.Error("spool", "err", err)
		return 1
	}
	defer sp.Close()

	replayPending := func() {
		pending, err := sp.Replay(context.Background())
		if err != nil {
			log.Warn("spool replay", "err", err)
			return
		}
		for _, obs := range pending {
			if err := st.ApplyObservation(context.Background(), obs); err != nil {
				log.Warn("replay apply", "err", err, "id", obs.ID)
				continue
			}
			_ = sp.Commit(context.Background(), obs.ID)
		}
		if len(pending) > 0 {
			log.Info("replayed observations", "count", len(pending))
		}
	}
	replayPending()

	reg := probe.NewRegistry(
		probe.NewHTTPProbe(), probe.NewICMPProbe(), probe.NewTCPProbe(),
		probe.NewTLSProbe(), probe.NewDNSProbe(), probe.NewSSHProbe(),
	)
	sched := schedule.New(st, sp, reg, clock.NewReal(), *workers, log)
	svc := &app.Service{Store: st, Spool: sp, Scheduler: sched, RequireAuth: *requireAuth}
	sched.OnStateChange = func(ctx context.Context, m domain.Monitor, prev, next domain.CheckState, msg string) {
		_ = svc.HandleStateChange(ctx, m, prev, next, msg)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	sched.Start(ctx)

	notifyReg := notify.NewRegistry(
		notify.NewWebhook(), notify.NewNtfy(), notify.NewSMTP(),
		notify.NewSlack(), notify.NewDiscord(), notify.NewTelegram(),
	)

	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		hour := time.NewTicker(time.Hour)
		defer hour.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if ids, err := svc.ExpireMaintenance(context.Background()); err != nil {
					log.Warn("maint expiry", "err", err)
				} else if len(ids) > 0 {
					log.Info("cleared expired maintenance", "count", len(ids))
				}
				if err := svc.DrainOutbox(context.Background(), notifyReg); err != nil {
					log.Warn("notify drain", "err", err)
				}
				replayPending()
			case <-hour.C:
				if err := svc.RunRetention(context.Background()); err != nil {
					log.Warn("retention", "err", err)
				}
			}
		}
	}()

	srv := api.New(svc)
	handler := http.Handler(srv.Handler())
	if nets, err := proxytrust.ParseCIDRs(*trustedProxies); err != nil {
		log.Error("trusted-proxies", "err", err)
		return 2
	} else if len(nets) > 0 {
		handler = (&proxytrust.Trust{Nets: nets}).Middleware(handler)
		log.Info("trusted proxies enabled", "cidrs", *trustedProxies)
	}

	httpSrv := &http.Server{Addr: *httpAddr, Handler: handler}
	tlsMode := "off"
	var tlsCfg *tls.Config

	switch {
	case *acmeDomain != "":
		cache := *acmeCache
		if cache == "" {
			cache = filepath.Join(*dataDir, "acme")
		}
		m := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(*acmeDomain),
			Cache:      autocert.DirCache(cache),
			Email:      *acmeEmail,
		}
		tlsCfg = m.TLSConfig()
		tlsMode = "acme:" + *acmeDomain
		// Prefer :443 when ACME is on and default loopback was left unchanged.
		if *httpAddr == buildinfo.DefaultHTTPAddr {
			*httpAddr = ":443"
			httpSrv.Addr = *httpAddr
		}
	case *tlsSelfSigned:
		cert, key, err := tlsutil.EnsureSelfSigned(filepath.Join(*dataDir, "tls"), "netwatch.local")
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
	case *tlsCert != "" || *tlsKey != "":
		if *tlsCert == "" || *tlsKey == "" {
			log.Error("both --tls-cert and --tls-key are required")
			return 2
		}
		tlsCfg, err = tlsutil.LoadServerTLS(*tlsCert, *tlsKey)
		if err != nil {
			log.Error("tls cert", "err", err)
			return 1
		}
		tlsMode = "files"
	}
	if tlsCfg != nil {
		httpSrv.TLSConfig = tlsCfg
	}

	ln, err := net.Listen("tcp", *httpAddr)
	if err != nil {
		log.Error("listen", "err", err)
		return 1
	}

	sock := *sockPath
	if sock == "" {
		sock = filepath.Join(*dataDir, "netwatch.sock")
	}
	_ = os.Remove(sock)
	uln, err := net.Listen("unix", sock)
	if err != nil {
		log.Error("unix listen", "err", err)
		return 1
	}
	_ = os.Chmod(sock, 0o660)
	unixSrv := &http.Server{
		Handler: handler,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if auth.SameUser(c) {
				return auth.WithPeerCred(ctx)
			}
			return ctx
		},
	}

	log.Info("daemon listening",
		"http", ln.Addr().String(), "tls", tlsMode, "sock", sock, "data", *dataDir, "spool", spoolDir, "version", buildinfo.Version)

	errCh := make(chan error, 2)
	go func() {
		if tlsCfg != nil {
			errCh <- httpSrv.ServeTLS(ln, "", "")
			return
		}
		errCh <- httpSrv.Serve(ln)
	}()
	go func() { errCh <- unixSrv.Serve(uln) }()

	select {
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = httpSrv.Shutdown(shutdownCtx)
		_ = unixSrv.Shutdown(shutdownCtx)
		sched.Stop()
		_ = sp.Sync()
		_ = os.Remove(sock)
		return 0
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			log.Error("serve", "err", err)
			return 1
		}
		return 0
	}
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

// PrintBanner is unused helper for smoke scripts.
func PrintBanner() { fmt.Println(buildinfo.Name) }
