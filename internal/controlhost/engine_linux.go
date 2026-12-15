package controlhost

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

type Backend interface {
	Observe(context.Context, Job) (ctrl.Observation, error)
	Apply(context.Context, Job, ctrl.Request) string
	Restore(context.Context, Job) error
}

type helper struct {
	mutation             sync.Mutex // Serialize manager changes, including daemon reloads shared by different timers.
	files                fileTrust
	configPath, stateDir string
	backend              Backend
	client               *http.Client
	now                  func() time.Time
	clock                clockState // Set before starting a pass and read by all target polls.
}

type pairing struct {
	job                Job
	origin, token, key string
}

func (h *helper) pairing(target string) (pairing, error) {
	var p pairing
	c, err := h.files.config(h.configPath)
	if err != nil {
		return p, err
	}
	j, err := c.job(target)
	if err != nil {
		return p, err
	}
	token, err := h.files.token(j.TokenFile)
	if err != nil {
		return p, err
	}
	// A copied credential would send two timers' observations to one pairing.
	for _, other := range c.Jobs {
		if other.Target == target {
			continue
		}
		if otherToken, err := h.files.token(other.TokenFile); err == nil && token == otherToken {
			return p, errors.New("control token shared by multiple targets")
		}
	}
	return pairing{job: j, origin: c.ServerURL, token: token, key: binding(c.ServerURL, j, token)}, nil
}

func (h *helper) observe(ctx context.Context, j Job) *ctrl.Observation {
	o, err := h.backend.Observe(ctx, j)
	if err != nil || o.Validate() != nil {
		log.Printf("cannot observe control target %s", j.Target)
		return nil
	}
	return &o
}

func (h *helper) path(target string) string {
	return filepath.Join(h.stateDir, "ledger-"+target+".json")
}

// Re-read local authorization after the network round trip, including any edits
// made while fetching unit state. Only a matching mapping may consume the reply.
func (h *helper) consume(ctx context.Context, p pairing, l *ledger, r ctrl.Request) error {
	h.mutation.Lock()
	defer h.mutation.Unlock()
	epoch, _, validID := ctrl.SplitRequestID(r.ID)
	if !validID {
		return errors.New("invalid delivered request ID")
	}
	if l.Epoch != h.clock.Epoch {
		if h.clock.Epoch == "" {
			return errors.New("missing recovery clock for an existing target")
		}
		// Retain claims, acknowledgments, and any uncertain action. The new
		// namespace has its own floor and starts with a full local cooldown.
		l.Epoch, l.HighWater, l.LastStart = h.clock.Epoch, h.clock.HighWater, h.clock.RecoveredAt
	}
	path := h.path(p.job.Target)
	sum, err := digest(r)
	if err != nil {
		return err
	}
	if prior := l.lookup(r.ID); prior != nil {
		if prior.Binding != p.key || prior.Digest != sum {
			return errors.New("request ID reused with different contents or pairing")
		}
		if prior.ReceiptConflict {
			return nil
		}
		l.Pending = prior.ID
		return l.save(path)
	}
	var observed *ctrl.Observation
	if p.job.check(r, h.now()) == "" && !l.Hold {
		observed = h.observe(ctx, p.job)
	}
	fresh, err := h.pairing(p.job.Target)
	if err != nil {
		return err
	}
	if fresh.key != p.key {
		return errors.New("local control pairing changed")
	}
	now := h.now()
	at := now.Unix()
	if at <= 0 {
		return errors.New("invalid host clock")
	}
	l.HighWater = max(l.HighWater, h.clock.HighWater)
	if err := l.makeRoom(at); err != nil {
		return err
	}
	code := fresh.job.check(r, now)
	switch {
	case epoch != h.clock.Epoch:
		code = "denied"
	case code != "":
	case at < l.HighWater || l.Hold:
		code = "denied"
	case l.LastStart != 0 && at-l.LastStart < int64(fresh.job.CooldownSeconds):
		code = "busy"
	case ctx.Err() != nil || observed == nil:
		code = "failed"
	case r.Action == "run_now" && observed.Running:
		code = "busy"
	}
	rec := record{ID: r.ID, Code: code, Binding: p.key, Digest: sum, At: at}
	if slices.Contains([]string{"pause", "resume", "run_now", "reschedule"}, r.Action) {
		rec.Action = r.Action
		rec.Schedule = r.Schedule
	}
	l.HighWater = max(l.HighWater, at)
	l.Pending = r.ID
	previousStart := l.LastStart
	if code == "" {
		// The on-disk default is the recovery disposition after an interrupted claim.
		rec.Code = "uncertain"
		l.LastStart = at
		l.Hold = true
	}
	l.Records = append(l.Records, rec)
	if err := l.save(path); err != nil {
		return err
	}
	if code == "" {
		beforeApply := h.now()
		switch {
		case beforeApply.Unix() < at:
			code = "denied"
		case r.Validate(beforeApply) != nil:
			code = "expired"
		case ctx.Err() != nil:
			code = "failed"
		default:
			code = h.backend.Apply(ctx, fresh.job, r)
			if (ctrl.Receipt{ID: r.ID, Code: code}).Validate() != nil {
				code = "uncertain"
			}
		}
		// A schedule preflight refusal performed no mutation. Keep its receipt
		// and the cooldown from the most recent actual attempt.
		if code == ctrl.ScheduleTooSoon {
			l.LastStart = previousStart
		}
		l.lookup(r.ID).Code = code
		l.Hold = code == "uncertain"
		if err := l.save(path); err != nil {
			return err
		}
	}
	log.Printf("control target=%s request=%s action=%s result=%s", p.job.Target, r.ID, rec.Action, code)
	return nil
}

// Each successful poll acknowledges exactly the receipt sent in that exchange.
// A transport error, revocation or malformed reply leaves it on disk for retry.
func (h *helper) exchange(ctx context.Context, p pairing, l *ledger) (ctrl.Reply, error) {
	msg := ctrl.Poll{Epoch: h.clock.Epoch, Observed: h.observe(ctx, p.job)}
	if rec := l.lookup(l.Pending); rec != nil && rec.Binding == p.key {
		msg.Receipt = &ctrl.Receipt{ID: rec.ID, Code: rec.Code}
	}
	reply, err := poll(ctx, h.client, p.origin, p.token, msg)
	if errors.Is(err, errReceiptConflict) && msg.Receipt != nil {
		// Keep the claim, digest and uncertainty hold. Only this rejected
		// acknowledgement leaves the outgoing queue.
		l.lookup(msg.Receipt.ID).ReceiptConflict = true
		l.Pending = ""
		if err := l.save(h.path(p.job.Target)); err != nil {
			return ctrl.Reply{}, err
		}
		log.Printf("control target=%s request=%s receipt rejected; retained local outcome=%s", p.job.Target, msg.Receipt.ID, msg.Receipt.Code)
		return ctrl.Reply{}, nil
	}
	if err != nil {
		return reply, err
	}
	if msg.Receipt != nil {
		l.Pending = ""
		if err := l.save(h.path(p.job.Target)); err != nil {
			return ctrl.Reply{}, err
		}
	}
	return reply, nil
}

func (h *helper) cycle(ctx context.Context, target string) error {
	p, err := h.pairing(target)
	if err != nil {
		return err
	}
	l, err := h.files.ledger(h.path(target))
	if err != nil {
		return err
	}
	reply, err := h.exchange(ctx, p, l)
	if err != nil || reply.Request == nil {
		return err
	}
	if err := h.consume(ctx, p, l, *reply.Request); err != nil {
		return err
	}

	fresh, err := h.pairing(target)
	if err != nil {
		return err
	}
	if fresh.key != p.key {
		return errors.New("pairing changed before acknowledgment")
	}
	// Limit each pass to one action per target. A new request returned by the
	// acknowledgment remains outstanding on the server until its own receipt.
	_, err = h.exchange(ctx, fresh, l)
	return err
}

func (h *helper) pass(ctx context.Context) error {
	c, err := h.files.config(h.configPath)
	if err != nil {
		return err
	}
	h.clock, err = h.files.checkpoint(filepath.Join(h.stateDir, "clock"), h.now().Unix())
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	limit := make(chan struct{}, 8)
	errs := make([]error, len(c.Jobs))
	for i, j := range c.Jobs {
		if ctx.Err() != nil {
			break
		}
		limit <- struct{}{}
		wg.Go(func() {
			defer func() { <-limit }()
			if err := h.cycle(ctx, j.Target); err != nil {
				errs[i] = fmt.Errorf("%s: %w", j.Target, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (h *helper) restore(ctx context.Context, target string) error {
	c, err := h.files.config(h.configPath)
	if err != nil {
		return err
	}
	j, err := c.job(target)
	if err != nil {
		return err
	}
	if err := h.backend.Restore(ctx, j); err != nil {
		return err
	}
	path := h.path(j.Target)
	l, err := h.files.ledger(path)
	if err != nil {
		return err
	}
	if l.Hold {
		l.Hold = false
		return l.save(path)
	}
	return nil
}

func Run(ctx context.Context, configPath string, once bool, recoverClock bool, restoreTarget string, backend Backend) error {
	if os.Geteuid() != 0 {
		return errors.New("root is required for host control")
	}
	h := helper{files: fileTrust{root: "/"}, configPath: configPath, stateDir: DefaultState,
		backend: backend, client: newClient(), now: time.Now}
	if _, err := h.files.config(configPath); err != nil {
		return err
	}
	lock, err := h.files.lockState(h.stateDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	defer h.client.CloseIdleConnections()
	if recoverClock {
		return h.recoverClock()
	}
	if restoreTarget != "" {
		return h.restore(ctx, restoreTarget)
	}
	for {
		err := h.pass(ctx)
		if once {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			log.Print(err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(15 * time.Second):
		}
	}
}
