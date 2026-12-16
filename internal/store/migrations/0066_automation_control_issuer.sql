-- Historical actor labels cannot identify a deleted and recreated account.
-- Leave legacy requests unbound so the delivery check can record the outcome.
ALTER TABLE automation_control_requests ADD COLUMN actor_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL;
CREATE INDEX automation_control_issuer ON automation_control_requests(actor_user_id) WHERE actor_user_id IS NOT NULL;

CREATE TRIGGER automation_control_lost_authority AFTER UPDATE OF state ON automation_control_requests
WHEN NEW.state='authorization_lost_after_delivery' AND NEW.action IN ('resume','pause','reschedule') BEGIN
    UPDATE automation_control_grants SET needs_observation=1 WHERE id=NEW.grant_id;
END;
