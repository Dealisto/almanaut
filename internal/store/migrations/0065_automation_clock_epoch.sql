-- Freeze the namespace when the administrator queues the action. A recovery
-- poll may never assign its new namespace to previously queued work.
ALTER TABLE automation_control_grants ADD COLUMN clock_epoch TEXT NOT NULL DEFAULT '';
ALTER TABLE automation_control_requests ADD COLUMN clock_epoch TEXT NOT NULL DEFAULT '';
