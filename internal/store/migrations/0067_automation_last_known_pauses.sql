DROP VIEW automation_display_pauses;
DROP VIEW automation_control_pauses;
CREATE VIEW automation_last_known_pauses AS
SELECT g.automation_id, json_extract(g.observation,'$.paused_since') AS since,
    coalesce(r.actor,'unknown (host)') AS actor, g.id AS grant_id, g.observed_at, g.needs_observation
FROM automation_control_grants g
LEFT JOIN automation_control_requests r ON r.grant_id=g.id AND r.confirmed_pause_since>0
    AND r.confirmed_pause_since=json_extract(nullif(g.observation,''),'$.paused_since')
WHERE json_extract(nullif(g.observation,''),'$.paused')=1;

-- Only an observation still considered current can suppress a missed report.
CREATE VIEW automation_control_pauses AS
SELECT automation_id, since, actor, grant_id, observed_at
FROM automation_last_known_pauses WHERE needs_observation=0;

CREATE VIEW automation_display_pauses AS
SELECT a.id AS automation_id, coalesce(p.since,0) AS since, coalesce(p.actor,'') AS actor,
    coalesce(p.observed_at,0) AS observed_at, coalesce(p.needs_observation,0) AS needs_observation,
    coalesce(r.grant_id,0) AS retained_grant_id,
    coalesce(r.since,0) AS retained_since, coalesce(r.actor,'') AS retained_actor,
    coalesce(r.observed_at,0) AS retained_observed_at, coalesce(r.target,'') AS retained_target,
    coalesce(r.host_label,'') AS retained_host
FROM automations a LEFT JOIN automation_last_known_pauses p ON p.automation_id=a.id
LEFT JOIN automation_retained_pauses r ON r.grant_id=(
    SELECT grant_id FROM automation_retained_pauses WHERE automation_id=a.id ORDER BY grant_id DESC LIMIT 1)
WHERE p.automation_id IS NOT NULL OR r.grant_id IS NOT NULL;
