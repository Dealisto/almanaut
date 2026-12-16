# Report scheduled automations

Create an automation for the job and copy its numeric inventory ID. The host
continues to schedule and execute its own job. Send observations to
`POST /api/automations/{id}/runs` over HTTPS. Use an editor or administrator account
to create a bearer token with the `automation-report` scope. Generate one
unique `run_id` per invocation and reuse it for both phases and any retries.
Supply RFC3339 timestamps with an offset.

```json
{"run_id":"39ba5dbd-a341-4ddd-a9ba-7403971a3acc","status":"running","started_at":"2026-07-01T09:00:00Z"}
```

```json
{"run_id":"39ba5dbd-a341-4ddd-a9ba-7403971a3acc","status":"success","started_at":"2026-07-01T09:00:00Z","completed_at":"2026-07-01T09:02:14Z"}
```

Use `failed` for a nonzero exit status. A terminal report can arrive on its own.
The API retains up to 200 runs per automation. Keep script text, arguments,
stdout, stderr and environment variables out of reports. Put credentials only
in the authorization header.

## Shell

The Linux examples use a local spool on the job host. Copy
[run-with-report](../examples/automation-reporting/run-with-report) and
[send-reports](../examples/automation-reporting/send-reports) into
`/usr/local/bin` as executables. Use a separate spool directory for each
automation. For example, create `/var/lib/reporting/42` owned by the job
account with mode 0700. Run both commands as that account. Store a single
header line in `/etc/reporting/42.header` readable only by the reporting
account (mode 0600):

```text
Authorization: Bearer <automation-report-token>
```

Invoke the job through the wrapper:

```sh
ALMANAUT_REPORT_DIR=/var/lib/reporting/42 /usr/local/bin/run-with-report /opt/jobs/refresh-index
```

The wrapper saves small JSON files by atomic rename. It passes the job's
arguments, exported variables, working directory, umask and standard streams
through and returns its exit status, even when the spool is unavailable.
Jobs can use names such as `run_id`, `started` and `status` in their own environment. A separate invocation sends queued reports with curl:

```sh
ALMANAUT_REPORT_DIR=/var/lib/reporting/42 /usr/local/bin/send-reports \
    https://inventory.example/api/automations/42/runs /etc/reporting/42.header
```

The sender needs curl and `flock` (util-linux). Simultaneous senders skip a busy
spool. A timeout, revoked credential or other delivery error leaves the claimed
report available for the next pass. The spool keeps the latest pending start
and latest pending completion, so overlapping executions or a prolonged outage
can coalesce reports. Choose a sender cadence shorter than the normal job
interval for the most complete history. Retrying after a lost acknowledgment
uses the original report ID and timestamps.

## Cron

In the job account's crontab, schedule transmission independently:

```cron
ALMANAUT_REPORT_DIR=/var/lib/reporting/42
*/15 * * * * /usr/local/bin/run-with-report /opt/jobs/refresh-index
* * * * * /usr/local/bin/send-reports https://inventory.example/api/automations/42/runs /etc/reporting/42.header
```

## systemd timer

Keep the existing payload timer. In its service, run the wrapper under the job
account. Preserve the original command arguments and other service settings.

```ini
[Service]
Type=oneshot
User=jobs
Environment=ALMANAUT_REPORT_DIR=/var/lib/reporting/42
ExecStart=/usr/local/bin/run-with-report /opt/jobs/refresh-index
```

Use a separate `automation-reports.service` for the sender:

```ini
[Unit]
Description=Send pending automation reports

[Service]
Type=oneshot
User=jobs
Environment=ALMANAUT_REPORT_DIR=/var/lib/reporting/42
ExecStart=/usr/local/bin/send-reports https://inventory.example/api/automations/42/runs /etc/reporting/42.header
```

A matching `automation-reports.timer` activates the sender, including after a
restart with pending files:

```ini
[Unit]
Description=Check for pending automation reports

[Timer]
OnBootSec=15s
OnUnitInactiveSec=30s
AccuracySec=1s

[Install]
WantedBy=timers.target
```

Enable the sender timer on the job host when ready. Its service owns any network
wait and its own exit status. A reporting outage leaves future payload timer
activations independent of the sender.

## Alerts

Enable alerts on each automation that should notify. A failed report can alert
immediately at the next check. For missing reports, set **Expected interval
(minutes)** to the longest acceptable gap, allowing for execution time, sender
cadence and scheduling jitter. Zero disables missing-report alerts. A start
without a completion can also become late. The literal schedule is descriptive.

Configure at least one existing notification channel on the server
(`ALMANAUT_NTFY_URL` or `ALMANAUT_DISCORD_WEBHOOK_URL`). The automation alert
job checks on startup and then every minute by default. Set
`ALMANAUT_AUTOMATION_ALERT_INTERVAL` to a positive Go duration such as `30s`
to change that cadence independently of expiry notifications.

Consecutive failed completions form one episode until a later successful completion. Start reports leave it open. The server orders accepted terminal reports by completion time, with the stored row ID breaking ties. A delayed success between two failures can therefore distinguish two episodes. Missed deadlines are tracked independently.

The first check for a destination URL starts at the current episode count for each automation. It sends one alert if an episode is still open and skips earlier, recovered episodes. This baseline applies once per destination URL. For a known destination, newly monitored jobs start at zero, so a failure followed by recovery before the next check is still reported. Changing the host, enabling the job or its alerts, or changing the expected interval also starts a new monitoring period. A rotated URL gets its own starting count. When a known destination becomes reachable again or its original URL is restored, one alert per automation summarizes the number of missed failure episodes, including any that have since recovered. A successful send acknowledges only the episodes counted for that message. Later episodes remain pending. Counts survive server restarts and pruning of the 200-run history. The host spool can coalesce reports during a reporting outage, and the server can only count reports it accepts. A receiver that accepts a message just before a lost acknowledgment or server crash can see it again.

Re-enabling the automation or its alerts, moving it to another host, or changing the expected interval starts a fresh monitoring period and clears its backlog. A job without a report in that period gets its full interval before a missed-deadline alert. On upgrade from the older single-incident tracker, Almanaut carries forward the unresolved failure visible in retained evidence and its surviving receipts. Earlier recovered episodes have incomplete delivery history.
