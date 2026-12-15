CREATE TABLE automation_scripts (
    automation_id INTEGER PRIMARY KEY REFERENCES automations(id) ON DELETE CASCADE,
    upload_hash TEXT NOT NULL UNIQUE,
    captured_at TEXT NOT NULL DEFAULT '',
    digest TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '' CHECK(length(CAST(source AS BLOB)) <= 65536)
);

CREATE TRIGGER automation_script_identity_changed
AFTER UPDATE OF host_id, script_path ON automations
WHEN OLD.host_id IS NOT NEW.host_id OR OLD.script_path IS NOT NEW.script_path
BEGIN
    DELETE FROM automation_scripts WHERE automation_id = NEW.id;
END;
