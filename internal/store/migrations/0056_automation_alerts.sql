-- One current incident per automation and channel. A fresh attempt gets a new
-- ID so a receipt from an in-flight send cannot acknowledge a replacement.
CREATE TABLE automation_alerts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    automation_id INTEGER NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    channel TEXT NOT NULL,
    destination TEXT NOT NULL,
    incident TEXT NOT NULL,
    event_at TEXT NOT NULL,
    run_row_id INTEGER NOT NULL,
    lease_until INTEGER NOT NULL,
    delivered INTEGER NOT NULL DEFAULT 0 CHECK (delivered IN (0,1)),
    UNIQUE (automation_id, channel)
);

CREATE TRIGGER automations_alert_policy_changed AFTER UPDATE OF
    host_id, enabled, alerts_enabled, expected_interval_minutes ON automations
WHEN OLD.host_id IS NOT NEW.host_id OR OLD.enabled != NEW.enabled OR
     OLD.alerts_enabled != NEW.alerts_enabled OR
     OLD.expected_interval_minutes != NEW.expected_interval_minutes BEGIN
    UPDATE automations SET monitoring_since=strftime('%Y-%m-%dT%H:%M:%fZ','now')
        WHERE id=NEW.id AND OLD.host_id IS NOT NEW.host_id;
    DELETE FROM automation_alerts WHERE automation_id=OLD.id;
END;

-- A successful completion between checks rearms a previous failure, including
-- when a running row becomes terminal. Delayed evidence predating the failure
-- must leave its receipt intact. Event times are normalized, fixed-width UTC.
CREATE TRIGGER automation_alerts_recover_insert AFTER INSERT ON automation_runs
WHEN NEW.status='success' BEGIN
    DELETE FROM automation_alerts WHERE automation_id=NEW.automation_id
        AND incident='failed' AND (event_at, run_row_id) < (NEW.event_at, NEW.id);
END;
CREATE TRIGGER automation_alerts_recover_update AFTER UPDATE OF status ON automation_runs
WHEN NEW.status='success' BEGIN
    DELETE FROM automation_alerts WHERE automation_id=NEW.automation_id
        AND incident='failed' AND (event_at, run_row_id) < (NEW.event_at, NEW.id);
END;
