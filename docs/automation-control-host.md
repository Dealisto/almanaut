# Host control for systemd timers

The optional Linux helper polls one locally configured Almanaut origin. Each pairing grants access to one local target. A host owner chooses the timer, service, permitted actions, schedule limits and cooldown. The host continues scheduling jobs during a server outage. Cron and Proxmox jobs support inventory and reporting only. [Automation inventory and pairing](automations.md)

## Prepare a host

From a source checkout, build the helper with `CGO_ENABLED=0 go build -trimpath -o almanaut-control ./cmd/almanaut-control` on Linux. Provision the resulting binary and the following files on the participating host.

The example target `report` runs a harmless foreground oneshot at 03:00 local time. Adapt these files on the host that owns the job. Inspect the payload, its service account and every way it can start. The service manager must provide `/usr/bin/systemctl` and `/usr/bin/busctl` with JSON property output. [Deployment examples](../packaging/automation-control/)

| Destination | Root-owned contents and permissions |
| --- | --- |
| `/usr/local/sbin/almanaut-control` | Linux helper executable, mode 0755 |
| `/etc/almanaut-control` | Private directory, mode 0700, with `config.json` adapted from the example and one token file per job, each mode 0600 |
| `/etc/systemd/system/report.timer` and `report.service` | Regular files, mode 0644. Keep the timer’s negative path condition in its main fragment. |
| `/etc/systemd/system/report.timer.d` | Pre-create this dedicated, empty directory with mode 0755. The helper manages `90-almanaut-schedule.conf` inside it. |
| `/var/lib/almanaut-control` | Persistent private state, mode 0700. The packaged service provisions it with `StateDirectory=`. Back it up with its ownership and permissions. |
| `/etc/systemd/system/almanaut-control.service` | Hardened polling service, mode 0644. Adjust its exact `ReadWritePaths=` entry for each mapped timer. |

Use real directories throughout these paths, with root ownership and no group or other write access. Keep the unit files free of symlinks and hard links. The host checks ownership while walking the directories. At the first action it records the identities of the state and drop-in directories, both unit files, their content digests, the original schedule, the timer's enablement and its active state.

Set `server_url` to the intended HTTPS origin. Certificates use the host trust store and normal hostname verification. The helper refuses redirects and permits plain HTTP only on numeric loopback. Pair the inventory record with the local target and save its single polling credential in the matching token file. Choose the smallest action set the job needs. With `reschedule`, list permitted forms and supply both interval bounds if allowing intervals. Set `cooldown_seconds` to the minimum elapsed time between actions on this target. Optional `earliest_minute`, `latest_minute` and `allowed_weekdays` narrow calendar permissions. [Example configuration](../packaging/automation-control/config.example.json)

Inspect the units with `systemd-analyze verify` and `systemctl cat`. Load the local definitions with `systemctl daemon-reload`. Establish the desired initial timer enablement and active state locally. Confirm the pairing and selected actions before starting the polling service. The `-once` flag performs one live poll and can apply a pending request. Stop the service before using a separate helper process with the same state directory.

The helper runs as root so the system manager accepts start, stop and reload requests. Its unit drops Linux capabilities, enables `NoNewPrivileges`, uses a read-only system with `ProtectSystem=strict`, private temporary storage, a 96 MiB memory limit and a 32-task limit. Persistent writable paths are the state directory and each explicitly named timer drop-in directory. All enablement links stay under host administration. Never add `/etc/systemd/system`, the manager runtime directory or a shared wants directory to `ReadWritePaths`. Access to the system manager bus remains privileged. A compromised Almanaut server can request every action permitted by the host and misrepresent the actor or the server's own history. Protect the executable, local configuration, token and independent host records accordingly.

## Supported timer profile

The helper verifies the manager's effective properties on every observation and before acting. Both unit IDs and fragment paths must match their local mapping exactly. Use plain, non-template unit names. Supply a foreground `Type=oneshot` service with `Restart=no`, `RemainAfterExit=no` and no independent enablement. The timer must trigger precisely this service, and the service must report this timer as its sole triggering unit. Other installed schedulers and manual invocations of a script outside systemd require the host owner's inspection.

The timer fragment accepts `Description`, `Documentation`, the required `ConditionPathExists=!/var/lib/almanaut-control/paused-TARGET`, and the timer settings listed below. An explicit `Unit=` must match the configured service. The supported install target is `timers.target`. Use exactly one of these effective schedules.

| Form | Effective systemd settings |
| --- | --- |
| Interval | Matching `OnActiveSec=15min` and `OnUnitActiveSec=15min`, with a whole-minute value between 1 and 10080. The first interval starts when the timer activates. Subsequent intervals are relative to the service's last activation. |
| Daily | One local `OnCalendar=*-*-* 03:00:00` expression at a whole minute. |
| Weekly | One local `OnCalendar=Mon,Fri *-*-* 04:30:00` expression. The helper also reads systemd's normalized weekday ranges. All seven weekdays normalize to daily. |

`AccuracySec=` and `Persistent=` are supported. Accuracy can affect the actual wake-up time. Mixed calendars, separate boot triggers, clock-change triggers, randomized offsets, explicit calendar time zones and other timer options fall outside this profile. The helper rejects additional timer and service drop-ins, including inherited or distribution-wide ones, pending definition changes, masked or transient units, and missing or inconsistent manager properties. A disabled timer can be observed only while the manager confirms its reverse trigger relationship. A host with an incompatible timer can keep reporting runs.

**Pause** writes a durable marker first, then stops the timer. Its negative condition blocks timer startup after reboot. The currently running job can finish. **Resume** removes the marker and starts the timer if it was active when paused. With a persistent calendar timer, systemd can immediately run a missed activation. **Run now** queues a start of the idle mapped service. The host refuses a queued or running service and a paused timer. A successful receipt records queue acceptance. Use the job's own run reports for the payload outcome. **Reschedule** writes a typed override and reloads systemd. A manager reload also reads other pending local unit changes. Active timers pick up the new schedule and a deadline that is already due can fire. A paused timer keeps its marker. [Timer activation and persistence](https://www.freedesktop.org/software/systemd/man/latest/systemd.timer.html)

The reported schedule comes from the manager's `TimersCalendar` and `TimersMonotonic` properties. The helper reads the timer's enabled state, pause marker, service activity, next deadline and last activation. Zero timestamps indicate that the manager has no value. The system time zone comes from `/etc/localtime` pointing into `/usr/share/zoneinfo`, or UTC when localtime is absent. Calendar times follow the manager's local-zone rules across daylight-saving transitions. For instance, a daily 02:30 job in America/New_York skips the nonexistent spring-forward time. Inspect the next occurrence locally with `systemd-analyze calendar '*-*-* 02:30:00'`. [Timer properties](https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.systemd1.html)

## Inspect and restore offline

Stop the polling service first. Keep the token, local mapping, units, marker, ledger and state directory in place. Inspect the timer and service before clearing an uncertain request. Check the payload's own records if a run may have started.

```sh
systemctl stop almanaut-control.service
systemctl cat report.timer report.service
systemctl show report.timer -p UnitFileState -p Triggers -p TimersCalendar -p TimersMonotonic -p ActiveState
systemctl show report.service -p TriggeredBy -p ActiveState -p Job
journalctl -u report.timer -u report.service -u almanaut-control.service
/usr/local/sbin/almanaut-control -restore report
systemctl list-timers --all report.timer
```

Run the recovery command as root. It uses the local baseline in `/var/lib/almanaut-control/original-report.json` and needs no network. It verifies both files and their mapping, removes its generated override, reloads the manager when needed, clears the pause marker and restores the original timer activity. It verifies the effective schedule and unchanged enablement before releasing the baseline. An active persistent calendar timer can catch up immediately during restoration. Completed payload actions cannot be undone.

If a local administrator changed the unit identity, enablement or effective mapping, automatic restoration refuses the change. Keep polling stopped. Compare the saved baseline with the base fragments, actual drop-ins, enablement links and journal. If the helper is unavailable, a host administrator can stop the mapped timer, remove only the verified generated override, reload systemd, verify the original schedule and triggering service, remove only that target's pause marker, and re-establish the recorded enablement and activity. Preserve the claim ledger. Reconcile the mapping and local state before permitting further polls. Restore the target before intentionally replacing its unit files or changing its allowlist mapping.

## Migrate one cron entry

For a daily cron entry such as `0 3 * * * reportuser /usr/local/bin/report`, keep a copy of the original line and inspect its effective environment, working directory, credentials, output handling and run-reporting wrapper. A per-user crontab omits the username column.

1. Adapt the example service to run the same executable in the foreground as `User=reportuser`. Replace the example's `DynamicUser=yes` with the intended account settings. Set the required working directory, arguments and environment locally. Keep the job's reporting and exit-status behavior.
2. Adapt the example timer to `OnCalendar=*-*-* 03:00:00`. Check the host time zone. Choose the missed-run behavior explicitly with `Persistent=`. Validate both units and inspect the calendar with `systemd-analyze calendar`.
3. During a quiet window, check that the old job has finished, disable its single cron line and reload the local units. Enable and start the new timer. Confirm its next activation and its first report. Keep the helper stopped until the schedule and host-local limits have been checked.
4. To revert the migration, restore any controlled settings locally, stop and disable the new timer, confirm the service is idle and restore the saved cron line. This avoids having two schedulers invoke the same payload.

On the timer control page, select an action to review its confirmation before sending it to the helper. If a recent typed host schedule differs from the inventory, **Update the documentation to match the host** updates the inventory schedule only. It does not change the timer on the host. Reload the page if the pairing, observation, or documented schedule changes before the update.
