// Command aes runs Exams, the Penlumen Assessment and Exam System (AES): tests, CA and
// exams for schools that use Penlumen School, or on its own.
//
// A school can just double-click aes.exe: it creates its settings file next
// to itself, opens the browser at the setup page, and runs until its window
// is closed.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // time zones even on systems without them (Windows, distroless)

	"github.com/penlumen/penlumen.aes/internal/auth"
	"github.com/penlumen/penlumen.aes/internal/config"
	"github.com/penlumen/penlumen.aes/internal/db"
	"github.com/penlumen/penlumen.aes/internal/schoolsync"
	"github.com/penlumen/penlumen.aes/internal/sms"
	"github.com/penlumen/penlumen.aes/internal/store"
	"github.com/penlumen/penlumen.aes/internal/tlscert"
	"github.com/penlumen/penlumen.aes/internal/update"
	"github.com/penlumen/penlumen.aes/internal/web"
)

// errRestart asks main to start again with the settings just saved.
var errRestart = errors.New("restart")

// errRelaunch asks main to start the program again from its file: an update
// has just replaced it.
var errRelaunch = errors.New("relaunch")

// version is set at build time (-ldflags "-X main.version=1.0.42") by the
// release workflow; "dev" builds aren't updated.
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	setConsoleTitle("Exams " + version)
	update.CleanUp() // the program an update replaced, if any

	first := config.Getenv("AES_UPDATED") == "" // AMS_UPDATED from an older program that installed this one
	for {
		err := run(ctx, first)
		first = false
		if errors.Is(err, errRestart) {
			slog.Info("restarting with the new settings")
			continue
		}
		if errors.Is(err, errRelaunch) {
			slog.Info("starting the updated program")
			if err := relaunch(); err != nil {
				slog.Error("couldn't start the updated program; start Exams again", "error", err)
				os.Exit(1)
			}
			return
		}
		if err != nil {
			slog.Error("exams stopped", "error", err)
			if ownConsole() {
				// Double-clicked: keep the window open so the message can be read.
				fmt.Fprintf(os.Stderr, "\n  Exams couldn't start: %v\n\n  Press Enter to close this window.", err)
				fmt.Scanln()
			}
			os.Exit(1)
		}
		return
	}
}

func run(ctx context.Context, first bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.Created {
		slog.Info("settings file created", "file", cfg.File)
	}
	// Stops the sync and clean-up when this run ends (on a restart too).
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	database, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer database.Close()
	slog.Info("database", "kind", database.Dialect)
	if err := database.Migrate(); err != nil {
		return err
	}

	sessions := auth.NewSessions(cfg.SessionSecret, cfg.SecureCookies())
	// Penlumen School is optional. With it, Exams keeps a copy of its people,
	// classes and terms (synced now, every few minutes and on its webhooks)
	// and offers "Sign in with your school portal"; without it, Exams has its
	// own. Either way Exams works when Penlumen School is down.
	var school *sms.Client
	var syncer *schoolsync.Syncer
	issuer := ""
	if cfg.Connected() {
		issuer = cfg.SMSIssuer
		school = sms.New(cfg.SMSIssuer, cfg.ClientID, cfg.ClientSecret)
		syncer = schoolsync.New(school, store.New(database))
		syncer.Start(ctx)
		slog.Info("penlumen school connected", "issuer", cfg.SMSIssuer)
	} else {
		slog.Info("running on its own: no penlumen school connected")
	}
	signIn := auth.New(issuer, cfg.ClientID, cfg.ClientSecret, cfg.BaseURL+"/auth/callback", sessions)

	// https:// with Exams' own certificate, for students on other computers
	// (browsers only allow camera, microphone and screen sharing over https://).
	var certs *tlscert.Files
	httpsPort := ""
	if cfg.HTTPSAddr != "" {
		if f, err := tlscert.Ensure(filepath.Dir(cfg.File)); err != nil {
			slog.Warn("https is off: couldn't make Exams' certificate", "error", err)
		} else {
			certs = &f
			_, httpsPort, _ = net.SplitHostPort(cfg.HTTPSAddr)
		}
	}
	var caPEM []byte
	if certs != nil {
		caPEM = certs.CAPEM
	}

	restart := make(chan struct{}, 1)
	relaunchNow := make(chan struct{}, 1)
	app := web.New(web.Options{
		CACertPEM:     caPEM,
		HTTPSPort:     httpsPort,
		DB:            database,
		Auth:          signIn,
		School:        school,
		Sync:          syncer,
		BaseURL:       cfg.BaseURL,
		PortalURL:     cfg.PortalURL,
		WebhookSecret: cfg.WebhookSecret,
		Location:      cfg.Location,
		Settings: &web.Settings{
			Config:  cfg,
			Version: version,
			Restart: func() {
				select {
				case restart <- struct{}{}:
				default:
				}
			},
			Relaunch: func() {
				select {
				case relaunchNow <- struct{}{}:
				default:
				}
			},
		},
	})
	// Photos and alerts from camera, sound and screen monitoring are kept 30
	// days after an exam closes.
	app.StartCleanup(ctx)
	// Looks for a newer release now and then, to tell administrators.
	app.StartUpdateChecks(ctx)

	routes := app.Routes()
	newServer := func(h http.Handler) *http.Server {
		return &http.Server{
			Handler:           h,
			ReadHeaderTimeout: 10 * time.Second,
			// Scanned scripts (written exams) can take a while to upload.
			ReadTimeout:  2 * time.Minute,
			WriteTimeout: 2 * time.Minute,
			IdleTimeout:  2 * time.Minute,
		}
	}
	srv := newServer(app.ToHTTPS(routes))
	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("can't listen on %s (is Exams already running, or is another program using that port? Change AES_ADDR in %s): %w", cfg.Addr, cfg.File, err)
	}

	errs := make(chan error, 2)
	go func() { errs <- srv.Serve(listener) }()
	slog.Info("exams listening", "addr", cfg.Addr, "url", cfg.BaseURL)

	var tlsSrv *http.Server
	if certs != nil {
		tlsListener, err := net.Listen("tcp", cfg.HTTPSAddr)
		if err != nil {
			slog.Warn("https is off: can't listen", "addr", cfg.HTTPSAddr, "error", err)
			certs, httpsPort = nil, ""
		} else {
			tlsSrv = newServer(routes)
			tlsSrv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{certs.Certificate}, MinVersion: tls.VersionTLS12}
			go func() { errs <- tlsSrv.Serve(tls.NewListener(tlsListener, tlsSrv.TLSConfig)) }()
			slog.Info("exams https listening", "addr", cfg.HTTPSAddr, "names", certs.Names)
		}
	}
	local := localURL(cfg.Addr)
	banner(cfg, local, httpsPort)
	if first && ownConsole() && config.Getenv("AES_OPEN_BROWSER") != "0" {
		openBrowser(local)
	}

	shutdown := func() error {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		if tlsSrv != nil {
			_ = tlsSrv.Shutdown(stopCtx)
		}
		return srv.Shutdown(stopCtx)
	}
	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-restart:
		if err := shutdown(); err != nil {
			return err
		}
		return errRestart
	case <-relaunchNow:
		if err := shutdown(); err != nil {
			return err
		}
		return errRelaunch
	case <-ctx.Done():
		slog.Info("shutting down")
		return shutdown()
	}
	return nil
}

// localURL is the address to open on this computer.
func localURL(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		port = "8080"
	}
	if port == "80" {
		return "http://localhost"
	}
	return "http://localhost:" + port
}

func banner(cfg config.Config, local, httpsPort string) {
	var b strings.Builder
	fmt.Fprintf(&b, "\n  Exams %s is running.\n\n", version)
	fmt.Fprintf(&b, "  Open %s in your browser.\n", local)
	if httpsPort != "" {
		_, httpPort, _ := net.SplitHostPort(cfg.Addr)
		b.WriteString("\n  Students and staff on other computers open, on the school network:\n")
		for _, ip := range tlscert.LocalIPv4() {
			fmt.Fprintf(&b, "    https://%s:%s   (set a computer up once at http://%s:%s/certificate)\n", ip, httpsPort, ip, httpPort)
		}
	} else if cfg.BaseURL != local {
		fmt.Fprintf(&b, "  Students and staff on other computers open %s\n", cfg.BaseURL)
	}
	fmt.Fprintf(&b, "\n  Settings: %s\n", cfg.File)
	if ownConsole() {
		b.WriteString("  Close this window to stop Exams.\n")
	} else {
		b.WriteString("  Press Ctrl+C to stop.\n")
	}
	fmt.Fprintln(os.Stdout, b.String())
}
