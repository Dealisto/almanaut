CREATE TABLE automation_control_grants (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    automation_id INTEGER NOT NULL UNIQUE REFERENCES automations(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    target TEXT NOT NULL,
    last_poll INTEGER NOT NULL DEFAULT 0,
    observed_at INTEGER NOT NULL DEFAULT 0,
    needs_observation INTEGER NOT NULL DEFAULT 0,
    observation TEXT NOT NULL DEFAULT ''
);

CREATE TABLE automation_control_requests (
    id TEXT PRIMARY KEY NOT NULL,
    grant_id INTEGER NOT NULL REFERENCES automation_control_grants(id) ON DELETE CASCADE,
    automation_id INTEGER NOT NULL,
    label TEXT NOT NULL,
    actor TEXT NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('pause','resume','run_now','reschedule')),
    schedule TEXT NOT NULL,
    issued_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    state TEXT NOT NULL DEFAULT 'queued',
    delivered INTEGER NOT NULL DEFAULT 0,
    previous_pause_since INTEGER NOT NULL DEFAULT 0,
    confirmed_pause_since INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX automation_control_active ON automation_control_requests(grant_id)
    WHERE state IN ('queued','dispatched');
CREATE INDEX automation_control_deadline ON automation_control_requests(expires_at)
    WHERE state IN ('queued','dispatched');
CREATE INDEX automation_control_recent ON automation_control_requests(grant_id, issued_at DESC);
CREATE UNIQUE INDEX automation_control_pause ON automation_control_requests(grant_id, confirmed_pause_since)
    WHERE confirmed_pause_since>0;

-- Write history at the transition, including cascades from inventory replacement,
-- record deletion, host reassignment or revocation. Only typed request fields enter history.
CREATE TRIGGER automation_control_queued AFTER INSERT ON automation_control_requests BEGIN
    INSERT INTO changelog(entity_type,entity_id,label,action,actor,changes,created_at)
    VALUES ('automation',NEW.automation_id,NEW.label,'control',NEW.actor,
        json_array(json_object('field',NEW.action,'new',NEW.state),json_object('field','Request','new',NEW.id),
            json_object('field','Pairing ID','new',CAST(NEW.grant_id AS TEXT)),json_object('field','Schedule','new',NEW.schedule)),strftime('%Y-%m-%dT%H:%M:%SZ',NEW.issued_at,'unixepoch'));
END;
CREATE TRIGGER automation_control_transition AFTER UPDATE OF state ON automation_control_requests
WHEN OLD.state != NEW.state BEGIN
    INSERT INTO changelog(entity_type,entity_id,label,action,actor,changes,created_at)
    VALUES ('automation',NEW.automation_id,NEW.label,'control',NEW.actor,
        json_array(json_object('field',NEW.action,'old',OLD.state,'new',NEW.state),json_object('field','Request','new',NEW.id)),
        strftime('%Y-%m-%dT%H:%M:%SZ',NEW.updated_at,'unixepoch'));
END;
CREATE TRIGGER automation_control_abandoned BEFORE DELETE ON automation_control_requests
WHEN OLD.state IN ('queued','dispatched','timed_out') BEGIN
    INSERT INTO changelog(entity_type,entity_id,label,action,actor,changes,created_at)
    VALUES ('automation',OLD.automation_id,OLD.label,'control',OLD.actor,
        json_array(json_object('field',OLD.action,'old',OLD.state,'new',
            CASE OLD.state WHEN 'queued' THEN 'abandoned' ELSE 'abandoned (outcome unknown)' END),
            json_object('field','Request','new',OLD.id)),strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER automation_control_rebind AFTER UPDATE OF scheduler_kind,host_id,script_path ON automations
WHEN OLD.host_id IS NOT NEW.host_id OR OLD.scheduler_kind != NEW.scheduler_kind OR OLD.script_path != NEW.script_path BEGIN
    DELETE FROM automation_control_grants WHERE automation_id=OLD.id;
END;

CREATE VIEW automation_control_pauses AS
SELECT g.automation_id, json_extract(g.observation,'$.paused_since') AS since,
    coalesce(r.actor,'unknown (host)') AS actor
FROM automation_control_grants g
LEFT JOIN automation_control_requests r ON r.grant_id=g.id AND r.confirmed_pause_since>0
    AND r.confirmed_pause_since=json_extract(nullif(g.observation,''),'$.paused_since')
WHERE g.needs_observation=0 AND json_extract(nullif(g.observation,''),'$.paused')=1;

-- A delivered mutation that times out may have changed the previously
-- observed timer. Keep its last snapshot for inspection until the host reports.
CREATE TRIGGER automation_control_timeout AFTER UPDATE OF state ON automation_control_requests
WHEN NEW.state='timed_out' AND NEW.action IN ('resume','pause','reschedule') BEGIN
    UPDATE automation_control_grants SET needs_observation=1 WHERE id=NEW.grant_id;
END;
