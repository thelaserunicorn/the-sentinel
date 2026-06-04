// The Sentinel — a minimal HTTP/HTTPS uptime monitor.
//
// The program wires the storage layer, the HTTP/HTTPS checker, and a
// background scheduler into a single net/http server. The web UI is
// server-side rendered with html/template.
package main

import (
	"context"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/rashid/the-sentinel/internal/handlers"
	"github.com/rashid/the-sentinel/internal/monitor"
	"github.com/rashid/the-sentinel/internal/scheduler"
	"github.com/rashid/the-sentinel/internal/storage"
)


func main() {
	var (
		addr      = flag.String("addr", ":8080", "HTTP listen address")
		dbPath    = flag.String("db", "./data/sentinel.db", "SQLite database file path")
		tplDir    = flag.String("templates", "./web/templates", "Template directory")
		staticDir = flag.String("static", "./web/static", "Static asset directory")
		period    = flag.Duration("period", 10*time.Second, "Probe period")
		timeout   = flag.Duration("timeout", 6*time.Second, "Per-probe HTTP timeout")
	)
	flag.Parse()

	// Ensure the database parent directory exists so SQLite can create
	// the file on first run without us having to special-case it later.
	if err := os.MkdirAll(filepath.Dir(*dbPath), 0o755); err != nil {
		log.Fatalf("mkdir db dir: %v", err)
	}

	store, err := storage.Open(*dbPath)
	if err != nil {
		log.Fatalf("storage open: %v", err)
	}
	defer store.Close()

	pages, err := loadTemplates(*tplDir)
	if err != nil {
		log.Fatalf("templates: %v", err)
	}

	srv, err := handlers.New(store, pages, *staticDir)
	if err != nil {
		log.Fatalf("handlers: %v", err)
	}

	// Background scheduler runs until SIGINT/SIGTERM. We give it a fresh
	// background context (not r.Context()) because it outlives any
	// individual request.
	rootCtx, cancel := signal.NotifyContext(context.Background(),
		syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	checker := monitor.New(*timeout)
	sched := scheduler.New(store, checker, *period)
	go sched.Run(rootCtx)

	// http.Server with explicit timeouts is the modern best practice even
	// for small apps. IdleTimeout keeps keep-alive connections from
	// leaking in dev environments.
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           withLogger(rootMux(srv)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		log.Printf("the-sentinel: listening on %s (db=%s)", *addr, *dbPath)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-rootCtx.Done()
	log.Printf("the-sentinel: shutting down")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	_ = httpSrv.Shutdown(shutdownCtx)
}

// rootMux builds the top-level mux and registers every route.
func rootMux(srv *handlers.Server) *http.ServeMux {
	mux := http.NewServeMux()
	srv.Routes(mux)
	return mux
}

// loadTemplates parses the base layout and each page template into a
// *separate* template set, returning a map of page name -> set. We
// keep one set per page because html/template uses the *last defined*
// "body" block when several exist in the same set, and our pages each
// define their own body. Cloning a shared set is insufficient because
// Clone is shallow: the cloned set still contains every defined block
// from the source.
func loadTemplates(dir string) (map[string]*template.Template, error) {
	pages := []string{"dashboard", "form"}
	out := make(map[string]*template.Template, len(pages))
	for _, p := range pages {
		files := []string{
			filepath.Join(dir, "base.html"),
			filepath.Join(dir, p+".html"),
		}
		for _, f := range files {
			if _, err := os.Stat(f); err != nil {
				return nil, fmt.Errorf("template %s: %w", f, err)
			}
		}
		tpl, err := template.New(p).ParseFiles(files...)
		if err != nil {
			return nil, err
		}
		out[p] = tpl
	}
	return out, nil
}

// withLogger is a tiny request logger that writes a one-line summary.
func withLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rw, r)
		log.Printf("%s %s -> %d (%s)", r.Method, r.URL.Path, rw.status, time.Since(start))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}
