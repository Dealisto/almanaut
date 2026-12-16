CREATE TABLE automations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    host_id INTEGER REFERENCES hosts(id) ON DELETE SET NULL,
    scheduler_kind TEXT NOT NULL CHECK (scheduler_kind IN ('systemd', 'cron', 'proxmox', 'other')),
    schedule TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    script_path TEXT NOT NULL DEFAULT '',
    notes TEXT NOT NULL DEFAULT '',
    expected_interval_minutes INTEGER NOT NULL DEFAULT 0 CHECK (expected_interval_minutes BETWEEN 0 AND 5256000),
    alerts_enabled INTEGER NOT NULL DEFAULT 0 CHECK (alerts_enabled IN (0, 1)),
    monitoring_since TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE INDEX idx_automations_name ON automations(name, id);
CREATE INDEX idx_automations_host ON automations(host_id);
