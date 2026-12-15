-- Keep cleanup intent in the same commit as the retired bytes, including
-- deletes reached through foreign keys or identity-change triggers.
CREATE TABLE automation_script_cleanup (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    generation INTEGER NOT NULL,
    completed INTEGER NOT NULL,
    rebuild INTEGER NOT NULL
);
-- Migrate requests a rebuild only when script storage predates this upgrade.
INSERT INTO automation_script_cleanup VALUES (1, 0, 0, 0);

CREATE TRIGGER automation_script_removed AFTER DELETE ON automation_scripts BEGIN
    UPDATE automation_script_cleanup SET generation=generation+1 WHERE id=1;
END;

CREATE TRIGGER automation_script_replaced AFTER UPDATE OF source ON automation_scripts
WHEN OLD.source <> '' AND OLD.source <> NEW.source BEGIN
    UPDATE automation_script_cleanup SET generation=generation+1 WHERE id=1;
END;
