DROP TRIGGER automation_alerts_recover_insert;
DROP TRIGGER automation_alerts_recover_update;

-- One counter per monitoring period. The last pruned terminal outcome is
-- the predecessor of the oldest retained report, even after 200 starts.
ALTER TABLE automations ADD COLUMN failure_episodes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE automations ADD COLUMN pruned_run_failed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE automation_runs ADD COLUMN in_alert_period INTEGER NOT NULL DEFAULT 1;

CREATE TABLE automation_failure_deliveries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    automation_id INTEGER NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    channel TEXT NOT NULL,
    destination TEXT NOT NULL,
    delivered INTEGER NOT NULL DEFAULT 0,
    lease_until INTEGER NOT NULL,
    UNIQUE (automation_id, channel, destination)
);

-- Versions before 0060 discarded receipts on recovery. Carry forward the
-- unresolved episode and its known acknowledgements without replaying old,
-- already recovered failures of unknown delivery status.
UPDATE automation_runs AS r SET in_alert_period=0
WHERE julianday(received_at) < (SELECT julianday(monitoring_since) FROM automations WHERE id=r.automation_id);
UPDATE automations AS a SET pruned_run_failed=EXISTS (
    SELECT 1 FROM automation_alerts old WHERE old.automation_id=a.id AND old.incident='failed'
    AND NOT EXISTS (SELECT 1 FROM automation_runs r WHERE r.automation_id=a.id
                    AND r.in_alert_period AND r.status!='running' AND (r.event_at,r.id)<=(old.event_at,old.run_row_id))
);
UPDATE automations AS a SET failure_episodes=coalesce((
    SELECT status='failed' FROM automation_runs WHERE automation_id=a.id AND in_alert_period AND status!='running'
    ORDER BY event_at DESC,id DESC LIMIT 1
), pruned_run_failed) WHERE enabled AND alerts_enabled;
INSERT INTO automation_failure_deliveries (automation_id,channel,destination,delivered,lease_until)
SELECT old.automation_id,old.channel,old.destination,old.delivered,old.lease_until FROM automation_alerts old
JOIN automations a ON a.id=old.automation_id WHERE old.incident='failed' AND a.failure_episodes>0;
DELETE FROM automation_alerts WHERE incident='failed';

CREATE TRIGGER automation_failure_history_pruned AFTER DELETE ON automation_runs
WHEN OLD.in_alert_period AND OLD.status!='running' BEGIN
    UPDATE automations SET pruned_run_failed=(OLD.status='failed') WHERE id=OLD.automation_id;
END;

CREATE TRIGGER automation_failure_policy_changed AFTER UPDATE OF
    host_id, enabled, alerts_enabled, expected_interval_minutes ON automations
WHEN OLD.host_id IS NOT NEW.host_id OR OLD.enabled!=NEW.enabled OR OLD.alerts_enabled!=NEW.alerts_enabled
    OR OLD.expected_interval_minutes!=NEW.expected_interval_minutes BEGIN
    UPDATE automation_runs SET in_alert_period=0 WHERE automation_id=NEW.id AND in_alert_period;
    UPDATE automations SET failure_episodes=0, pruned_run_failed=0 WHERE id=NEW.id;
    DELETE FROM automation_failure_deliveries WHERE automation_id=NEW.id;
END;
