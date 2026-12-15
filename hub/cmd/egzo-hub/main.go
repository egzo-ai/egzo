// Command egzo-hub is the hub: the web UI over the egzo projects that link to it.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/auth"
	"github.com/egzo-ai/egzo/hub/internal/bridges"
	"github.com/egzo-ai/egzo/hub/internal/config"
	"github.com/egzo-ai/egzo/hub/internal/hub"
	"github.com/egzo-ai/egzo/hub/internal/preview"
	"github.com/egzo-ai/egzo/hub/internal/publicurl"
	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/hub/internal/web"
	"github.com/egzo-ai/egzo/internal/version"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "version") {
		fmt.Println("egzo-hub", version.Version)
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("egzo-hub stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Parse(os.Getenv)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	db, err := store.Open(filepath.Join(cfg.DataDir, "hub.db"))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }() // done with it: a failed close changes nothing
	public := cmp.Or(cfg.PublicURL, cfg.LinkURL)
	h := hub.New(db, log, hub.FeedOptions{PublicURL: public, VAPIDSubject: cfg.VAPIDSubject})
	if err := h.RecoverTasks(context.Background()); err != nil {
		return err
	}
	urls, err := publicurl.New(cfg.PublicURL, cfg.TrustedProxy)
	if err != nil {
		return err
	}
	generated, err := h.SetupSignIn(context.Background(), hub.SignInOptions{LocalLogin: cfg.LocalLogin, AdminPassword: cfg.AdminPassword, Issuer: cfg.OIDCIssuer})
	if err != nil {
		return err
	}
	if generated != "" {
		printPassword(generated)
	}
	var sso web.Authenticator
	if cfg.OIDCIssuer != "" {
		sso = auth.New(auth.Config{Issuer: cfg.OIDCIssuer, ClientID: cfg.OIDCClientID, ClientSecret: cfg.OIDCSecret, Scopes: cfg.OIDCScopes})
		redirect := "<the address people reach the hub at>/auth/callback"
		if cfg.PublicURL != "" {
			redirect = strings.TrimSuffix(cfg.PublicURL, "/") + "/auth/callback"
		}
		log.Info("single sign-on", "issuer", cfg.OIDCIssuer, "redirect", redirect)
	}
	previewScheme, _, _ := strings.Cut(cfg.PublicURL, "://")
	app, err := web.New(h, sso, web.Options{SSOName: cfg.OIDCName, LinkURL: cfg.LinkURL, OwnLink: cfg.LinkListen != "", PreviewDomain: cfg.PreviewDomain, PreviewScheme: previewScheme}, urls, log)
	if err != nil {
		return err
	}

	if cfg.PreviewDomain != "" {
		h.ServePreviews(previewScheme, cfg.PreviewDomain) // before a link can connect: each hears it when it does
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go h.Run(ctx)

	failed := make(chan error, 3)
	listen := func(server *http.Server, what string) *http.Server {
		log.Info("egzo-hub listening", "for", what, "addr", server.Addr, "version", version.Version)
		go func() {
			if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				failed <- fmt.Errorf("listen: %w", err)
			}
		}()
		return server
	}
	people := app.Handler()
	if len(cfg.Bridges) > 0 {
		people = withBridges(people, bridges.New(h, cfg.Bridges, cmp.Or(cfg.PublicURL, cfg.LinkURL), log).Handler())
		log.Info("chat bridges", "bridges", strings.Join(slices.Sorted(maps.Keys(cfg.Bridges)), ","), "path", bridges.Prefix)
	}
	servers := []*http.Server{listen(newServer(cfg.Listen, people, readLimit), "people")}
	if cfg.LinkListen != "" {
		servers = append(servers, listen(newServer(cfg.LinkListen, app.LinkHandler(), readLimit), "links"))
	}
	if cfg.PreviewDomain != "" {
		previews := preview.New(h.Previews(), app.PreviewGate(), preview.Options{Domain: cfg.PreviewDomain, Scheme: previewScheme, HostOf: urls.Host}, log)
		servers = append(servers, listen(preview.Listener(cfg.PreviewListen, previews), "previews"))
	}
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, server := range servers {
		if err := server.Shutdown(shutdown); err != nil {
			log.Warn("shut down a server", "addr", server.Addr, "err", err)
		}
	}
	return nil
}

// withBridges serves the bridge API next to the UI: it has tokens of its own, and none of the UI's cookies or origin checks.
func withBridges(app, api http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(bridges.Prefix+"/", api)
	mux.Handle("/", app)
	return mux
}

// readLimit is how long a request may take to arrive: every body the hub takes is small, so one that is still coming is somebody holding a
// connection open.
const readLimit = 30 * time.Second

// newServer limits what a connection may hold on to. A terminal or a link is unaffected: a WebSocket is hijacked, which clears these deadlines.
func newServer(addr string, handler http.Handler, read time.Duration) *http.Server {
	return &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: min(10*time.Second, read), ReadTimeout: read, IdleTimeout: 2 * time.Minute}
}

// printPassword shows the starter account's new password, once, on standard output: it is not kept anywhere else in clear.
func printPassword(password string) {
	fmt.Printf(`
==================================================================
  egzo hub: the starter account was given a password.

    username: %s
    password: %s

  It is shown this once. To choose it instead, or to reset it,
  set EGZO_ADMIN_PASSWORD and restart.
==================================================================

`, store.StarterUsername, password)
}
