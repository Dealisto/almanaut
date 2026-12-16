package controlhost

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

type clockState struct {
	HighWater   int64  `json:"high_water"`
	RecoveredAt int64  `json:"recovered_at"`
	Epoch       string `json:"epoch"`
}

func (t fileTrust) readClock(path string) (clockState, error) {
	var c clockState
	b, err := t.read(path, 256)
	if err != nil {
		return c, err
	}
	// Keep accepting the original decimal checkpoint until the operator
	// explicitly establishes a recovery epoch.
	if floor, err := strconv.ParseInt(string(b), 10, 64); err == nil && floor > 0 {
		return clockState{HighWater: floor}, nil
	}
	if err := ctrl.Decode(b, &c); err != nil || !ctrl.ValidID(c.Epoch) || c.RecoveredAt <= 0 || c.HighWater < c.RecoveredAt {
		return clockState{}, errors.New("invalid host clock checkpoint")
	}
	return c, nil
}

func (c clockState) save(path string) error {
	if c.Epoch == "" {
		return replaceFile(path, []byte(strconv.FormatInt(c.HighWater, 10)))
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return replaceFile(path, b)
}

// Ordinary passes only advance the clock. The exclusive state lock also
// prevents a recovery command from replacing this checkpoint during a poll.
func (t fileTrust) checkpoint(path string, now int64) (clockState, error) {
	if now <= 0 {
		return clockState{}, errors.New("invalid host clock")
	}
	c, err := t.readClock(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	if c.HighWater >= now {
		return c, nil
	}
	c.HighWater = now
	return c, c.save(path)
}

func (h *helper) recoverClock() error {
	path := filepath.Join(h.stateDir, "clock")
	f, err := h.files.openPrivate(path)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	now := h.now().Unix()
	if now <= 0 {
		return errors.New("invalid corrected host clock")
	}
	var epoch [16]byte
	rand.Read(epoch[:])
	c := clockState{HighWater: now, RecoveredAt: now, Epoch: hex.EncodeToString(epoch[:])}
	return c.save(path)
}
