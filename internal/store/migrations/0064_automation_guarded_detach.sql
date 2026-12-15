ALTER TABLE automation_control_grants ADD COLUMN detach_acknowledged INTEGER NOT NULL DEFAULT 0;

CREATE VIEW automation_protected_grants AS
SELECT g.id FROM automation_control_grants g
WHERE g.needs_observation OR json_extract(nullif(g.observation,''),'$.paused')=1
    OR EXISTS (SELECT 1 FROM automation_control_requests q WHERE q.grant_id=g.id AND q.state IN ('queued','dispatched'));

-- Every implicit rebind, inventory replacement and foreign-key cascade passes
-- through this guard. The admin revoke transaction acknowledges and deletes
-- the same grant under the same write lock.
CREATE TRIGGER automation_guard_detach BEFORE DELETE ON automation_control_grants
WHEN OLD.detach_acknowledged=0 AND EXISTS (SELECT 1 FROM automation_protected_grants WHERE id=OLD.id) BEGIN
    SELECT RAISE(ABORT,'automation_detach_required');
END;

CREATE TABLE automation_retained_pauses (
    grant_id INTEGER PRIMARY KEY,
    automation_id INTEGER NOT NULL REFERENCES automations(id) ON DELETE RESTRICT,
    target TEXT NOT NULL,
    host_label TEXT NOT NULL,
    since INTEGER NOT NULL,
    observed_at INTEGER NOT NULL,
    actor TEXT NOT NULL
);
CREATE INDEX automation_retained_by_job ON automation_retained_pauses(automation_id,grant_id DESC);

CREATE TRIGGER automation_guard_retained_pause BEFORE DELETE ON automations
WHEN EXISTS (SELECT 1 FROM automation_retained_pauses WHERE automation_id=OLD.id) BEGIN
    SELECT RAISE(ABORT,'automation_retained_pause');
END;

-- Read the most recent detached marker alongside a live pause, if present.
-- Previous grants never suppress monitoring or confer control on a new host.
CREATE VIEW automation_display_pauses AS
SELECT a.id AS automation_id, coalesce(p.since,0) AS since, coalesce(p.actor,'') AS actor,
    coalesce(p.observed_at,0) AS observed_at, coalesce(r.grant_id,0) AS retained_grant_id,
    coalesce(r.since,0) AS retained_since, coalesce(r.actor,'') AS retained_actor,
    coalesce(r.observed_at,0) AS retained_observed_at, coalesce(r.target,'') AS retained_target,
    coalesce(r.host_label,'') AS retained_host
FROM automations a LEFT JOIN automation_control_pauses p ON p.automation_id=a.id
LEFT JOIN automation_retained_pauses r ON r.grant_id=(
    SELECT grant_id FROM automation_retained_pauses WHERE automation_id=a.id ORDER BY grant_id DESC LIMIT 1)
WHERE p.automation_id IS NOT NULL OR r.grant_id IS NOT NULL;
