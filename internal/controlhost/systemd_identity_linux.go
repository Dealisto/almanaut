package controlhost

import ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"

func (m timerMapping) portable() timerMapping {
	for _, id := range []*fileIdentity{&m.TimerFile, &m.ServiceFile, &m.OverrideDir, &m.StateDir} {
		id.Device, id.Inode = 0, 0
	}
	return m
}

// Re-walk the configured paths. The original descriptors continue to anchor
// writes, while the manager addresses the units by name.
func (s Systemd) checkPaths(j Job, f *timerFiles) error {
	current, err := s.openFiles(j)
	if err != nil {
		return err
	}
	defer current.close()
	m, err := current.mapping(j, s.StateDir)
	if err != nil {
		return err
	}
	if f.pinned == nil || m != *f.pinned {
		return errMapping
	}
	return nil
}

// Keep the exact field order for canonical decoding of unversioned baselines.
type legacyIdentity struct {
	Device, Inode uint64
	Digest        string
}

type legacyOriginal struct {
	Mapping struct {
		Target, Timer, Service                        string
		TimerFile, ServiceFile, OverrideDir, StateDir legacyIdentity
	}
	Enabled, Active bool
	Schedule        ctrl.Schedule
}

func (f *timerFiles) original(j Job, current timerMapping) (*timerOriginal, error) {
	b, err := optionalFile(f, f.state, originalName(j))
	if err != nil || b == nil {
		return nil, err
	}
	if v, err := canonicalJSON[timerOriginal](b); err == nil {
		if v.Version != 2 || v.Mapping != current || v.Schedule.Validate() != nil {
			return nil, errMapping
		}
		return v, nil
	}
	v, err := canonicalJSON[legacyOriginal](b)
	if err != nil || v.Schedule.Validate() != nil {
		return nil, errMapping
	}
	m := v.Mapping
	if m.Target != j.Target || m.Timer != j.Timer || m.Service != j.Service ||
		m.TimerFile.Digest != current.TimerFile.Digest || m.ServiceFile.Digest != current.ServiceFile.Digest ||
		m.OverrideDir.Digest != "" || m.StateDir.Digest != "" ||
		m.TimerFile.Inode == 0 || m.ServiceFile.Inode == 0 || m.OverrideDir.Inode == 0 || m.StateDir.Inode == 0 {
		return nil, errMapping
	}
	return &timerOriginal{Mapping: current, Enabled: v.Enabled, Active: v.Active, Schedule: v.Schedule}, nil
}
