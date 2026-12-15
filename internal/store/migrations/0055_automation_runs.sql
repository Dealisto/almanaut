CREATE TABLE automation_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    automation_id INTEGER NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    run_id TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('running', 'success', 'failed')),
    started_at TEXT NOT NULL,
    completed_at TEXT NOT NULL,
    received_at TEXT NOT NULL,
    event_at TEXT GENERATED ALWAYS AS (CASE WHEN status = 'running' THEN started_at ELSE completed_at END) VIRTUAL,
    CHECK ((status = 'running' AND started_at <> '' AND completed_at = '') OR
           (status <> 'running' AND completed_at <> '' AND started_at <= completed_at)),
    UNIQUE (automation_id, run_id)
);
CREATE INDEX idx_automation_runs_latest ON automation_runs(automation_id, event_at DESC, id DESC);
