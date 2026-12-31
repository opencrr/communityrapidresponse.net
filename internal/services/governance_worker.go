package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	gosentry "github.com/getsentry/sentry-go"

	appSentry "github.com/opencrr/communityrapidresponse.net/internal/sentry"
)

// GovernanceJob is one named piece of periodic governance work.
type GovernanceJob struct {
	Name string
	Run  func(ctx context.Context) error
}

// GovernanceWorker runs registered jobs once at start and then every interval, in
// registration order, in one goroutine. Later governance tasks register their own
// jobs here, in cmd/server/main.go.
type GovernanceWorker struct {
	interval time.Duration

	mu      sync.Mutex
	jobs    []GovernanceJob
	names   map[string]bool
	started bool
}

const governanceMonitorSlug = "crr-governance-worker"

// NewGovernanceWorker creates a GovernanceWorker that runs its jobs every interval.
func NewGovernanceWorker(interval time.Duration) *GovernanceWorker {
	return &GovernanceWorker{interval: interval, names: map[string]bool{}}
}

// Register adds a job. It panics if called after Start, or with an empty or duplicate name.
func (w *GovernanceWorker) Register(job GovernanceJob) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started {
		panic("governance worker: Register called after Start")
	}
	if job.Name == "" {
		panic("governance worker: job name is empty")
	}
	if w.names[job.Name] {
		panic("governance worker: duplicate job name " + job.Name)
	}
	w.names[job.Name] = true
	w.jobs = append(w.jobs, job)
}

// Start runs every job at once and then every interval until ctx is done.
func (w *GovernanceWorker) Start(ctx context.Context) {
	w.mu.Lock()
	w.started = true
	w.mu.Unlock()

	intervalMinutes := int(w.interval.Minutes())
	if intervalMinutes < 1 {
		intervalMinutes = 1
	}
	monitorConfig := appSentry.IntervalSchedule(intervalMinutes, gosentry.MonitorScheduleUnitMinute)

	go func() {
		ticker := time.NewTicker(w.interval)
		defer ticker.Stop()

		if ctx.Err() == nil {
			w.runWithCheckIn(ctx, monitorConfig)
		}
		for {
			select {
			case <-ctx.Done():
				slog.Info("governance worker shutting down")
				return
			case <-ticker.C:
				if ctx.Err() != nil {
					return
				}
				w.runWithCheckIn(ctx, monitorConfig)
			}
		}
	}()

	slog.Info("governance worker started", "interval", w.interval)
}

func (w *GovernanceWorker) runWithCheckIn(ctx context.Context, monitorConfig *gosentry.MonitorConfig) {
	checkInID := appSentry.CheckIn(governanceMonitorSlug, gosentry.CheckInStatusInProgress, nil, monitorConfig)
	if err := w.RunOnce(ctx); err != nil {
		appSentry.CheckIn(governanceMonitorSlug, gosentry.CheckInStatusError, checkInID, monitorConfig)
	} else {
		appSentry.CheckIn(governanceMonitorSlug, gosentry.CheckInStatusOK, checkInID, monitorConfig)
	}
	gosentry.Flush(5 * time.Second)
}

// RunOnce runs every job once, synchronously, and returns the jobs' errors joined.
func (w *GovernanceWorker) RunOnce(ctx context.Context) error {
	w.mu.Lock()
	jobs := append([]GovernanceJob(nil), w.jobs...)
	w.mu.Unlock()

	var errs []error
	for _, job := range jobs {
		if ctx.Err() != nil {
			break
		}
		if err := runGovernanceJob(ctx, job); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", job.Name, err))
		}
	}
	return errors.Join(errs...)
}

// runGovernanceJob runs one job, turning a panic into an error, and reports a failure to slog and Sentry.
func runGovernanceJob(ctx context.Context, job GovernanceJob) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
		if err != nil {
			slog.Error("governance job failed", "job", job.Name, "error", err)
			_ = appSentry.CaptureError(err, "component", "governance_worker", "job", job.Name)
		}
	}()
	return job.Run(ctx)
}
