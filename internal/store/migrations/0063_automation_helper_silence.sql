DROP VIEW automation_control_pauses;
CREATE VIEW automation_control_pauses AS
SELECT g.automation_id, json_extract(g.observation,'$.paused_since') AS since,
    coalesce(r.actor,'unknown (host)') AS actor, g.id AS grant_id, g.observed_at
FROM automation_control_grants g
LEFT JOIN automation_control_requests r ON r.grant_id=g.id AND r.confirmed_pause_since>0
    AND r.confirmed_pause_since=json_extract(nullif(g.observation,''),'$.paused_since')
WHERE g.needs_observation=0 AND json_extract(nullif(g.observation,''),'$.paused')=1;

CREATE TABLE automation_silence_deliveries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    grant_id INTEGER NOT NULL REFERENCES automation_control_grants(id) ON DELETE CASCADE,
    channel TEXT NOT NULL,
    destination TEXT NOT NULL,
    lease_until INTEGER NOT NULL,
    delivered INTEGER NOT NULL DEFAULT 0,
    UNIQUE (grant_id, channel, destination)
);

-- Rearm on evidence even when the notifier missed the recovery between checks.
CREATE TRIGGER automation_helper_observed AFTER UPDATE OF observation ON automation_control_grants BEGIN
    DELETE FROM automation_silence_deliveries WHERE grant_id=NEW.id;
END;
CREATE TRIGGER automation_helper_policy_changed AFTER UPDATE OF enabled,alerts_enabled ON automations
WHEN OLD.enabled!=NEW.enabled OR OLD.alerts_enabled!=NEW.alerts_enabled BEGIN
    DELETE FROM automation_silence_deliveries WHERE grant_id IN (
        SELECT id FROM automation_control_grants WHERE automation_id=NEW.id
    );
END;
