package controlhost

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"syscall"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

const (
	maxRecords     = 256
	maxLedgerBytes = 256 << 10
	// Exceeds the longest valid envelope, including the protocol's clock tolerance.
	replayWindow = 10 * time.Minute
)

type record struct {
	ReceiptConflict bool           `json:"receipt_conflict,omitempty"`
	ID              string         `json:"id"`
	Code            string         `json:"code"`
	Action          string         `json:"action"`
	Schedule        *ctrl.Schedule `json:"schedule,omitempty"`
	At              int64          `json:"at"`
	Binding         string         `json:"binding"`
	Digest          string         `json:"digest"`
}

type ledger struct {
	Epoch     string   `json:"epoch,omitempty"`
	Version   int      `json:"version"`
	HighWater int64    `json:"high_water"`
	LastStart int64    `json:"last_start"`
	Pending   string   `json:"pending"`
	Hold      bool     `json:"hold"`
	Records   []record `json:"records"`
}

func (l *ledger) lookup(id string) *record {
	for i := range l.Records {
		if l.Records[i].ID == id {
			return &l.Records[i]
		}
	}
	return nil
}

func (l *ledger) validate() error {
	if l.Epoch != "" && !ctrl.ValidID(l.Epoch) || l.Version != 1 || l.HighWater < 0 || l.LastStart < 0 || l.LastStart > l.HighWater || len(l.Records) > maxRecords {
		return errors.New("invalid helper ledger")
	}
	seen := make(map[string]bool, len(l.Records))
	hasUncertain := false
	for _, r := range l.Records {
		epoch, _, _ := ctrl.SplitRequestID(r.ID)
		if (ctrl.Receipt{ID: r.ID, Code: r.Code}).Validate() != nil || r.At <= 0 || (epoch == l.Epoch && r.At > l.HighWater) || seen[r.ID] ||
			len(r.Binding) != 64 || len(r.Digest) != 64 {
			return errors.New("invalid helper claim")
		}
		seen[r.ID] = true
		hasUncertain = hasUncertain || r.Code == "uncertain"
	}
	if l.Pending != "" && !seen[l.Pending] || l.Hold && !hasUncertain {
		return errors.New("invalid helper ledger state")
	}
	return nil
}

func (t fileTrust) ledger(path string) (*ledger, error) {
	b, err := t.read(path, maxLedgerBytes)
	if errors.Is(err, os.ErrNotExist) {
		return &ledger{Version: 1}, nil
	}
	if err != nil {
		return nil, err
	}
	var l ledger
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, errors.New("unreadable helper ledger")
	}
	if err := l.validate(); err != nil {
		return nil, err
	}
	return &l, nil
}

func (l *ledger) makeRoom(now int64) error {
	if len(l.Records) < maxRecords {
		return nil
	}
	if now >= l.HighWater {
		for i, r := range l.Records {
			epoch, _, _ := ctrl.SplitRequestID(r.ID)
			if r.Code != "uncertain" && r.ID != l.Pending && (epoch != l.Epoch || now-r.At > int64(replayWindow/time.Second)) {
				l.Records = slices.Delete(l.Records, i, i+1)
				return nil
			}
		}
	}
	return errors.New("helper replay ledger is full")
}

// Callers hold the state directory lock. A fixed staging name bounds crash debris.
// A successful return means that both the contents and the rename reached disk.
func (l *ledger) save(path string) error {
	if err := l.validate(); err != nil {
		return err
	}
	b, err := json.Marshal(l)
	if err != nil || len(b) > maxLedgerBytes {
		return errors.New("cannot encode helper ledger")
	}
	return replaceFile(path, b)
}

func replaceFile(path string, b []byte) error {
	stage := path + ".new"
	if err := syscall.Unlink(stage); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(stage)
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(stage, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func binding(origin string, j Job, token string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s", origin, j.Target, j.Timer, j.Service, token)
	return hex.EncodeToString(h.Sum(nil))
}

func digest(r ctrl.Request) (string, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
