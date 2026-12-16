// Package job provides a small in-process scheduler: named recurring jobs,
// each run on its own goroutine with a per-job interval, plus manual triggers
// and live status for an admin page. Status is in-memory only and resets on
// restart, rebuilt from the first pass (mirrors kuma.Syncer.LastSync).
package job

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"
	"sync"
	"time"
)

// defaultTimeout bounds a single pass when a Definition leaves Timeout zero.
const defaultTimeout = time.Minute

// RunFunc is one execution of a job. It must honour ctx cancellation.
type RunFunc func(ctx context.Context) error

// Definition registers a recurring job with the runner.
type Definition struct {
	Name       string        // stable identifier, unique within a runner
	Title      string        // human-readable label for the admin page
	Interval   time.Duration // delay after a completed pass; <=0 => runs only at startup and on manual trigger
	MaxBackoff time.Duration // if greater than Interval, double the delay on consecutive failures up to this cap
	Timeout    time.Duration // per-pass bound; <=0 => defaultTimeout
	Run        RunFunc

	// RunManagesTimeout lets a multi-phase Run bound each phase from the parent
	// context. Timeout still bounds StartupDelay.
	RunManagesTimeout bool

	// StartupDelay uses the interval and persisted history to postpone the first
	// recurring pass. A missing callback, zero delay or lookup error runs it now.
	StartupDelay func(context.Context, time.Duration) (time.Duration, error)
}

// Status is an immutable snapshot of a job's live state.
type Status struct {
	Name     string
	Title    string
	Interval time.Duration
	LastRun  time.Time // zero => never ran
	NextRun  time.Time // zero => not scheduled yet
	LastErr  string    // "" => last pass succeeded (or never ran)
	LastDur  time.Duration
	Running  bool
	Runs     int64
}

type job struct {
	def     Definition
	trigger chan struct{} // size 1: coalesces manual runs

	mu         sync.Mutex
	lastRun    time.Time
	nextRun    time.Time
	lastErr    string
	lastDur    time.Duration
	retryDelay time.Duration
	running    bool
	runs       int64
}

func (j *job) status() Status {
	j.mu.Lock()
	defer j.mu.Unlock()
	return Status{
		Name: j.def.Name, Title: j.def.Title, Interval: j.def.Interval,
		LastRun: j.lastRun, NextRun: j.nextRun, LastErr: j.lastErr,
		LastDur: j.lastDur, Running: j.running, Runs: j.runs,
	}
}

// Runner owns a set of registered jobs and runs them until its context ends.
type Runner struct {
	log  *log.Logger
	mu   sync.Mutex
	jobs []*job
}

// New returns an empty runner. A nil logger defaults to log.Default().
func New(logger *log.Logger) *Runner {
	if logger == nil {
		logger = log.Default()
	}
	return &Runner{log: logger}
}

// Register adds a job. Call before Start. Registration order is the order
// Statuses reports, keeping the admin page stable.
func (r *Runner) Register(d Definition) {
	if d.Timeout <= 0 {
		d.Timeout = defaultTimeout
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs = append(r.jobs, &job{def: d, trigger: make(chan struct{}, 1)})
}

// Statuses returns a snapshot of every registered job, in registration order.
func (r *Runner) Statuses() []Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Status, len(r.jobs))
	for i, j := range r.jobs {
		out[i] = j.status()
	}
	return out
}

// Trigger requests an immediate extra pass of the named job. It returns false
// if no job has that name. A trigger arriving mid-pass coalesces into exactly
// one follow-up pass (the channel buffers a single pending run).
func (r *Runner) Trigger(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, j := range r.jobs {
		if j.def.Name == name {
			select {
			case j.trigger <- struct{}{}:
			default:
			}
			return true
		}
	}
	return false
}

// Start runs each job after its optional startup delay, then waits its interval after
// each completed pass. Manual triggers run early and restart that delay. Runs
// continue until ctx is cancelled. Call it in a goroutine; it
// blocks until ctx ends and all job loops have stopped.
func (r *Runner) Start(ctx context.Context) {
	r.mu.Lock()
	jobs := append([]*job(nil), r.jobs...)
	r.mu.Unlock()

	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j *job) {
			defer wg.Done()
			r.loop(ctx, j)
		}(j)
	}
	wg.Wait()
}

func (r *Runner) loop(ctx context.Context, j *job) {
	defer func() { j.mu.Lock(); j.nextRun = time.Time{}; j.mu.Unlock() }()
	if j.def.StartupDelay != nil && j.def.Interval > 0 {
		var delay time.Duration
		err := r.runSafely(ctx, j, j.def.Timeout, func(ctx context.Context) error {
			var err error
			delay, err = j.def.StartupDelay(ctx, j.def.Interval)
			return err
		})
		if err != nil {
			r.log.Printf("job %q: cannot determine startup delay: %v", j.def.Name, err)
		} else if delay > 0 {
			next := time.Now().Add(delay)
			j.mu.Lock()
			j.nextRun = next
			j.mu.Unlock()
			j.wait(ctx, next)
		}
	}
	for ctx.Err() == nil {
		r.pass(ctx, j)
		if ctx.Err() != nil {
			return
		}
		j.wait(ctx, j.status().NextRun)
	}
}

// wait returns on the scheduled deadline, a manual trigger, or shutdown.
// A zero deadline leaves a trigger-only job idle.
func (j *job) wait(ctx context.Context, next time.Time) {
	var tick <-chan time.Time
	if !next.IsZero() {
		timer := time.NewTimer(time.Until(next))
		defer timer.Stop()
		tick = timer.C
	}
	select {
	case <-ctx.Done():
	case <-tick:
	case <-j.trigger:
	}
}

// runSafely applies the requested timeout and converts callback panics to errors.
func (r *Runner) runSafely(ctx context.Context, j *job, timeout time.Duration, run RunFunc) (err error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	defer func() {
		if p := recover(); p != nil {
			r.log.Printf("job %q panicked: %v\n%s", j.def.Name, p, debug.Stack())
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	if err := run(ctx); err != nil {
		return err
	}
	// A callback can stop on cancellation without returning its own error.
	return ctx.Err()
}

// pass runs one bounded execution of j and records the outcome. One pass at a
// time per job (the loop is single-goroutine), so there is no intra-job overlap.
func (r *Runner) pass(ctx context.Context, j *job) {
	j.mu.Lock()
	j.running = true
	j.nextRun = time.Time{}
	j.mu.Unlock()

	start := time.Now()
	timeout := j.def.Timeout
	if j.def.RunManagesTimeout {
		timeout = 0
	}
	err := r.runSafely(ctx, j, timeout, j.def.Run)

	j.mu.Lock()
	j.running = false
	j.runs++
	j.lastRun = start
	j.lastDur = time.Since(start)
	delay := j.def.Interval
	backoff := delay > 0 && j.def.MaxBackoff > delay
	firstFailure := j.retryDelay == 0
	if backoff && err != nil {
		// Cap before adding to avoid overflowing a duration.
		prior := max(delay, j.retryDelay)
		delay = prior + min(prior, j.def.MaxBackoff-prior)
		j.retryDelay = delay
	} else {
		j.retryDelay = 0
	}
	if delay > 0 && ctx.Err() == nil {
		j.nextRun = time.Now().Add(delay)
	}
	if err != nil {
		j.lastErr = err.Error()
	} else {
		j.lastErr = ""
	}
	j.mu.Unlock()

	if err != nil {
		if !backoff {
			r.log.Printf("job %q: %v", j.def.Name, err)
		} else if firstFailure {
			r.log.Printf("job %q: %v. Retrying in %s with backoff up to %s; see Scheduled tasks for current status", j.def.Name, err, delay, j.def.MaxBackoff)
		}
	}
}
