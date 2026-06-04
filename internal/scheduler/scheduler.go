// Package scheduler periodically probes every monitor and persists the
// results. It is intentionally small: one ticker drives a single loop
// that fans out one goroutine per monitor.
package scheduler

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/rashid/the-sentinel/internal/monitor"
	"github.com/rashid/the-sentinel/internal/storage"
)

// Scheduler runs health checks on a fixed interval.
type Scheduler struct {
	store   *storage.Store
	checker *monitor.Checker
	period  time.Duration
}

// New constructs a Scheduler.
func New(store *storage.Store, checker *monitor.Checker, period time.Duration) *Scheduler {
	return &Scheduler{store: store, checker: checker, period: period}
}

// Run blocks until ctx is cancelled. It performs an initial pass on start
// so the dashboard has data right away, then loops on a fixed ticker.
func (s *Scheduler) Run(ctx context.Context) {
	log.Printf("scheduler: starting (period=%s)", s.period)

	// Prime the pump so the first dashboard render isn't all "unknown".
	s.runOnce(ctx)

	ticker := time.NewTicker(s.period)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Printf("scheduler: stopping")
			return
		case <-ticker.C:
			s.runOnce(ctx)
		}
	}
}

// runOnce pulls the current monitor list and probes each one in parallel.
// We re-query the monitor list on every tick so CRUD changes from the
// web layer take effect without needing a restart.
func (s *Scheduler) runOnce(ctx context.Context) {
	monitors, err := s.store.ListMonitors(ctx)
	if err != nil {
		log.Printf("scheduler: list monitors: %v", err)
		return
	}
	if len(monitors) == 0 {
		return
	}

	var wg sync.WaitGroup
	for _, m := range monitors {
		wg.Add(1)
		go func(m storage.Monitor) {
			defer wg.Done()
			// Each probe gets its own derived context with a hard deadline.
			// If the parent context is cancelled (server shutdown) we
			// bail out promptly instead of waiting for the HTTP timeout.
			probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()

			res := s.checker.Probe(probeCtx, m.URL)
			status := storage.StatusDown
			if res.Up {
				status = storage.StatusUp
			}
			if err := s.store.RecordProbe(ctx, m.ID, status, res.LatencyMs); err != nil {
				log.Printf("scheduler: record probe for %q: %v", m.Name, err)
			}
		}(m)
	}
	wg.Wait()
}
