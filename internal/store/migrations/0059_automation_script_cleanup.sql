-- Keep cleanup intent in the same commit as the retired bytes, including
-- deletes reached through foreign keys or identity-change triggers.
CREATE TABLE automation_script_cleanup (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    generation INTEGER NOT NULL,
    completed INTEGER NOT NULL,
    rebuild INTEGER NOT NULL
);
-- Retired copies from before secure_delete may occupy free pages or slack
-- within live pages. A one-time VACUUM also removes these unknown remnants.
INSERT INTO automation_script_cleanup VALUES (1, 1, 0, 1);

CREATE TRIGGER automation_script_removed AFTER DELETE ON automation_scripts BEGIN
    UPDATE automation_script_cleanup SET generation=generation+1 WHERE id=1;
END;

CREATE TRIGGER automation_script_replaced AFTER UPDATE OF source ON automation_scripts
WHEN OLD.source <> '' AND OLD.source <> NEW.source BEGIN
    UPDATE automation_script_cleanup SET generation=generation+1 WHERE id=1;
END;
