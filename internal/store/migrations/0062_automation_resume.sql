-- A confirmed resume starts a new missing-report window, including for rows
-- whose latest run still predates the pause. Failure delivery is independent.
ALTER TABLE automations ADD COLUMN resumed_at TEXT NOT NULL DEFAULT '';

CREATE TRIGGER automation_resume_alert_window AFTER UPDATE OF resumed_at ON automations
WHEN NEW.resumed_at != OLD.resumed_at BEGIN
    DELETE FROM automation_alerts WHERE automation_id=NEW.id;
END;
