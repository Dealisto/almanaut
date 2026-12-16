package main

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Dealisto/almanaut/internal/backup"
	"github.com/Dealisto/almanaut/internal/config"
	"github.com/Dealisto/almanaut/internal/job"
	"github.com/Dealisto/almanaut/internal/store"
)

func TestDatabaseBackupScheduleAcrossRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := filepath.Join(t.TempDir(), "source.db")
		db, err := store.Open(source)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := store.Migrate(db, ""); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		cfg := config.Config{BackupInterval: 24 * time.Hour, BackupTimeout: time.Minute, BackupRetentionTimeout: 2 * time.Minute}
		var manager *backup.Manager
		start := func() (*job.Runner, context.CancelFunc) {
			t.Helper()
			manager, err = backup.New(db, source, dir, 2, "test")
			if err != nil {
				t.Fatal(err)
			}
			runner := job.New(nil)
			runner.Register(manager.Job(cfg.BackupInterval, cfg.BackupTimeout, cfg.BackupRetentionTimeout))
			ctx, stop := context.WithCancel(t.Context())
			go runner.Start(ctx)
			synctest.Wait()
			return runner, func() { stop(); synctest.Wait() }
		}
		check := func(r *job.Runner, runs int64, next time.Time) {
			t.Helper()
			s := r.Statuses()[0]
			if s.LastErr != "" || s.Runs != runs || !s.NextRun.Equal(next) {
				t.Fatalf("after %d expected runs, next due %s: %+v", runs, next, s)
			}
		}

		checkHistory := func(newest, previous time.Time) {
			t.Helper()
			history, err := manager.List(t.Context())
			if err != nil || len(history) != 2 || !history[0].CreatedAt.Equal(newest) || !history[1].CreatedAt.Equal(previous) {
				t.Fatalf("want snapshots from %s and %s, got %+v, %v", newest, previous, history, err)
			}
		}

		first := time.Now()
		second := first.Add(cfg.BackupInterval)
		r, stop := start()
		check(r, 1, second)
		time.Sleep(cfg.BackupInterval)
		synctest.Wait()
		due := second.Add(cfg.BackupInterval)
		check(r, 2, due)
		stop()

		for range 3 {
			time.Sleep(6 * time.Hour)
			r, stop = start()
			check(r, 0, due)
			checkHistory(second, first)
			stop()
		}
		r, stop = start()
		time.Sleep(time.Until(due))
		synctest.Wait()
		check(r, 1, due.Add(cfg.BackupInterval))
		checkHistory(due, second)
		stop()

		time.Sleep(time.Hour)
		r, stop = start()
		check(r, 0, due.Add(cfg.BackupInterval))
		r.Trigger("database-backup")
		synctest.Wait()
		manual := time.Now()
		check(r, 1, manual.Add(cfg.BackupInterval))
		checkHistory(manual, due)
		stop()

		time.Sleep(3 * cfg.BackupInterval)
		r, stop = start()
		defer stop()
		check(r, 1, time.Now().Add(cfg.BackupInterval))
		checkHistory(time.Now(), manual)
	})
}
