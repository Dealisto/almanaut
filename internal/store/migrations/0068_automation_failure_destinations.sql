-- A monitoring period ends with its automation. The destination remains known
-- across policy changes, deletions, inventory replacements and URL rotation.
CREATE TABLE automation_failure_destinations (
    channel TEXT NOT NULL,
    destination TEXT NOT NULL,
    PRIMARY KEY (channel, destination)
) WITHOUT ROWID;

INSERT INTO automation_failure_destinations (channel, destination)
SELECT channel, destination FROM automation_failure_deliveries
UNION
SELECT channel, destination FROM automation_alerts;
