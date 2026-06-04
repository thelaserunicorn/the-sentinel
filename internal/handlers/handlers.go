// Package handlers implements the HTTP layer for the monitoring dashboard.
// It uses only the standard library and html/template for SSR.
package handlers

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/rashid/the-sentinel/internal/storage"
)

// Server bundles dependencies needed by HTTP handlers.
type Server struct {
	store     *storage.Store
	pages     map[string]*template.Template // page name -> compiled template set
	staticDir string
}

// New returns a configured Server. `pages` maps each page name to a
// pre-compiled template set. The map is expected to contain at least
// the "dashboard" and "form" pages.
func New(store *storage.Store, pages map[string]*template.Template, staticDir string) (*Server, error) {
	if _, ok := pages["dashboard"]; !ok {
		return nil, fmt.Errorf("handlers: missing dashboard template")
	}
	if _, ok := pages["form"]; !ok {
		return nil, fmt.Errorf("handlers: missing form template")
	}
	return &Server{
		store:     store,
		pages:     pages,
		staticDir: staticDir,
	}, nil
}

// Routes registers every HTTP route on the given mux.
func (s *Server) Routes(mux *http.ServeMux) {
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir(s.staticDir))))
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/new", s.handleNew)
	mux.HandleFunc("/create", s.handleCreate)
	mux.HandleFunc("/edit", s.handleEdit)
	mux.HandleFunc("/update", s.handleUpdate)
	mux.HandleFunc("/delete", s.handleDelete)
}

// --- handler helpers ---

// viewData is the data passed to every page render.
type viewData struct {
	Title    string
	Flash    string
	Monitor  storage.Monitor
	Monitors []monitorView
}

// monitorView decorates a Monitor with computed display fields.
type monitorView struct {
	storage.Monitor
	Status        string // "UP" / "DOWN" / ""
	StatusKnown   bool
	LastChecked   string // formatted
	LatestLatency string // formatted latency of the most recent probe, e.g. "245ms" / "—"
}

// render executes the cloned template set for the given page, writing
// the result to w. The cloned set always contains exactly one
// {{define "body"}} block (the one belonging to this page), which the
// shared base layout pulls in via {{template "body" .}}.
func (s *Server) render(w http.ResponseWriter, page string, v viewData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	tpl, ok := s.pages[page]
	if !ok {
		log.Printf("template %s: no such page", page)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := tpl.ExecuteTemplate(w, "base.html", v); err != nil {
		log.Printf("template %s: %v", page, err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	monitors, err := s.store.ListMonitors(ctx)
	if err != nil {
		log.Printf("list monitors: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	views := make([]monitorView, 0, len(monitors))
	for _, m := range monitors {
		views = append(views, s.buildMonitorView(ctx, m))
	}
	s.render(w, "dashboard", viewData{
		Title:    "The Sentinel",
		Monitors: views,
	})
}

func (s *Server) handleNew(w http.ResponseWriter, r *http.Request) {
	s.render(w, "form", viewData{Title: "New monitor — The Sentinel"})
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	name, url := r.FormValue("name"), r.FormValue("url")
	if !validInput(name, url) {
		s.render(w, "form", viewData{
			Title: "New monitor — The Sentinel",
			Flash: "Please provide a name and a valid http(s) URL.",
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if _, err := s.store.CreateMonitor(ctx, name, url); err != nil {
		log.Printf("create monitor: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleEdit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	m, err := s.store.GetMonitor(ctx, id)
	if errors.Is(err, storage.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("get monitor: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	s.render(w, "form", viewData{
		Title:   "Edit monitor — The Sentinel",
		Monitor: m,
	})
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	name, url := r.FormValue("name"), r.FormValue("url")
	if !validInput(name, url) {
		http.Error(w, "name and valid url required", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.UpdateMonitor(ctx, id, name, url); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		log.Printf("update monitor: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.DeleteMonitor(ctx, id); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		log.Printf("delete monitor: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// buildMonitorView decorates a Monitor with the data the UI needs to render.
func (s *Server) buildMonitorView(ctx context.Context, m storage.Monitor) monitorView {
	v := monitorView{Monitor: m, LatestLatency: "—"}
	if probe, ok, err := s.store.LatestProbe(ctx, m.ID); err == nil && ok {
		v.Status = string(probe.Status)
		v.StatusKnown = true
		v.LastChecked = formatRelative(probe.Timestamp)
		// Latency is only meaningful for UP probes — a DOWN probe can be a
		// timeout (multi-second) and isn't comparable to a healthy one.
		if probe.Status == storage.StatusUp {
			v.LatestLatency = formatLatency(probe.LatencyMs)
		}
	} else {
		v.LastChecked = "—"
	}
	return v
}

// formatLatency renders a millisecond measurement in a human-friendly way.
// 1240ms -> "1.2s", 245ms -> "245ms", anything <1ms shows as "<1ms".
func formatLatency(ms int64) string {
	if ms < 1 {
		return "<1ms"
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	// One decimal place for sub-10s numbers, no decimals beyond that.
	if ms < 10000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%ds", ms/1000)
}

// validInput enforces a name and an http(s) URL — exactly the protocol set
// the spec requires us to monitor.
func validInput(name, url string) bool {
	if name == "" || url == "" {
		return false
	}
	return hasHTTPScheme(url)
}

// hasHTTPScheme accepts only the schemes we are explicitly required to
// monitor. It does a real parse via net/url so it catches things the
// prefix check would miss, e.g. "https://" (no host) or "https://:8080"
// (empty host with a port). "www" prefixes and explicit ports are fine
// out of the box because url.Parse handles them as part of the host.
func hasHTTPScheme(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if u.Host == "" {
		return false
	}
	return true
}

// formatRelative returns a short human-friendly "time since" string without
// pulling in a date library. Good enough for the dashboard.
func formatRelative(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return t.UTC().Format("2006-01-02 15:04 UTC")
	}
}
