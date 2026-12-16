package backup

import (
	"context"
	"fmt"
	"time"

	"github.com/Dealisto/almanaut/internal/job"
)

// Job schedules one verified snapshot and its retention pass at a time.
func (m *Manager) Job(interval, creationTimeout, retentionTimeout time.Duration) job.Definition {
	return job.Definition{
		Name:              "database-backup",
		Title:             "Database backup",
		Interval:          interval,
		Timeout:           creationTimeout,
		RunManagesTimeout: true,
		StartupDelay:      m.StartupDelay,
		Run: func(ctx context.Context) error {
			return m.run(ctx, creationTimeout, retentionTimeout)
		},
	}
}

// Hold the gate across publication and retention so a competing run cannot
// remove a snapshot while it is being verified.
func (m *Manager) run(ctx context.Context, creationTimeout, retentionTimeout time.Duration) error {
	createCtx, finishCreation := context.WithTimeout(ctx, creationTimeout)
	defer finishCreation()
	select {
	case m.gate <- struct{}{}:
		defer func() { <-m.gate }()
	case <-createCtx.Done():
		return createCtx.Err()
	}
	if err := createCtx.Err(); err != nil {
		return err
	}
	current, err := m.create(createCtx)
	if err != nil {
		return err
	}
	if err := createCtx.Err(); err != nil {
		return fmt.Errorf("snapshot saved, but creation was interrupted before retention: %w", err)
	}
	finishCreation()

	timedOut := fmt.Errorf("snapshot saved, but retention timed out after %s (ALMANAUT_BACKUP_RETENTION_TIMEOUT): %w", retentionTimeout, context.DeadlineExceeded)
	retentionCtx, finishRetention := context.WithTimeoutCause(ctx, retentionTimeout, timedOut)
	defer finishRetention()
	err = m.prune(retentionCtx, current)
	if err == nil {
		err = retentionCtx.Err()
	}
	if err != nil {
		if context.Cause(retentionCtx) == timedOut {
			return timedOut
		}
		return fmt.Errorf("snapshot saved, but retention failed: %w", err)
	}
	return nil
}
