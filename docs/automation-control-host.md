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

Use real directories throughout these paths, with root ownership and no group or other write access. Keep the unit files free of symlinks and hard links. The host checks ownership while walking the directories. At the first mutation it records each fragment and directory path, numeric owner and group, permission bits, both base fragments’ SHA-256 digests, the original schedule, enablement and activity. A backup can restore the same paths on a different filesystem. Preserve contents, ownership and modes. Device and inode numbers guard against replacements during an individual operation.

An older, unversioned baseline includes the unit names and digests but lacks ownership and mode fields. The helper checks the digests, mapped paths and current trust requirements. The next authorized mutation that needs the baseline records the inspected metadata. Check restored ownership and modes against your backup before the first poll after upgrading.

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

**Pause** writes a durable marker first, then stops the timer. Its negative condition blocks timer startup after reboot. The currently running job can finish. **Resume** removes the marker and starts the timer if it was active when paused. Confirm resume when it is safe for the job to run immediately. For example, a persistent calendar timer can catch up on a missed activation even after a schedule change or reboot. **Run now** queues a start of the idle mapped service. The host refuses a queued or running service and a paused timer. A successful receipt records queue acceptance. Use the job's own run reports for the payload outcome. **Reschedule** checks the first possible deadline of an unpaused timer before installing an override and again before reloading systemd. An identical effective schedule is acknowledged without a reload. While paused, the helper verifies that the timer is inactive and the pause marker is in place before reloading the schedule. Only an explicit resume clears the pause and permits catch-up. A manager reload also reads other pending local unit changes. Coordinate local unit edits and reloads with the helper. [Timer activation and persistence](https://www.freedesktop.org/software/systemd/man/latest/systemd.timer.html)

Allowing `pause`, `reschedule` and `resume` together can let the job run immediately on resume, even when `run_now` is disabled. The host’s `min_minutes` setting does not delay a catch-up run on resume.

### When a schedule change is refused

For intervals, the helper checks the requested period and the first possible activation separately. A period equal to `min_minutes` is allowed when the first deadline is safe. After a timer has triggered, systemd ignores an elapsed `OnActiveSec` on reload. An upcoming `OnActiveSec` still counts. The other deadline uses the later of the service’s last activation and the timer’s last trigger. The first deadline must allow at least the larger of `min_minutes` and `cooldown_seconds` since the most recent activation. The helper also reserves the 15-second manager timeout plus the action cooldown between the preflight check and the first possible run. Repeated changes use the same host history, and each successful change starts the action cooldown.

For a calendar change, the helper checks for a matching time since the manager’s scheduling base, including the persistent stamp when present. The protected window extends into the future by the larger of `min_minutes` and `cooldown_seconds`, plus the 15-second manager timeout. Even a requested time later today can have a missed occurrence yesterday.

A `schedule_too_soon` receipt means the host could not verify a safe first activation. Wait until after the next run and retry, or choose a longer interval or a later calendar occurrence. If the host permits it, pause the timer, change its schedule, and confirm resume when the job can safely run immediately. Choose an interval at least as long as the host cooldown, including while paused. Missing required timestamps, an unreadable persistent stamp or a local UTC-offset transition within the calendar window also cause a refusal. Check those host settings if the refusal persists.

The reported schedule comes from the manager's `TimersCalendar` and `TimersMonotonic` properties. The helper reads the timer's enabled state, pause marker, service activity, next deadline and last activation. Zero timestamps indicate that the manager has no value. The system time zone comes from `/etc/localtime` pointing into `/usr/share/zoneinfo`, or UTC when localtime is absent. Calendar times follow the manager's local-zone rules across daylight-saving transitions. For instance, a daily 02:30 job in America/New_York skips the nonexistent spring-forward time. Inspect the next occurrence locally with `systemd-analyze calendar '*-*-* 02:30:00'`. [Timer properties](https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.systemd1.html)

If the paired server returns HTTP 409 for a receipt (for example after a database restore), the helper records the conflict in the local journal and ledger, with the request ID and original outcome. It resumes ordinary observation on its next poll. The prior action stays consumed and an uncertain result keeps its local hold. Check the timer and the two histories before authorizing further work. Authentication and connection failures continue to retry the outstanding receipt.

## Recover after correcting the host clock or finding a corrupt checkpoint

If the host clock jumps forward and is then corrected, ordinary polling keeps the highest recorded time and refuses new mutations. A corrupt checkpoint also stops polling. The same offline command can replace its contents if the file still has the required ownership and private permissions. Leave the file and all ledgers in place. First verify the host's time and time synchronization. Install a compatible server and helper. As root, stop polling and establish a fresh request namespace for this helper:

```sh
systemctl stop almanaut-control.service
almanaut-control -recover-clock
systemctl start almanaut-control.service
```

The middle command runs offline under the helper's exclusive state lock. It atomically persists the corrected time and a random epoch for all local targets. Preserve the clock file, ledgers, timer baselines and pause markers. The next poll announces this epoch. A new administrator request can run after the full local cooldown from recovery. Requests queued before the first new poll retain their original IDs and cannot execute in the new epoch. Request identities and receipts in a recovered epoch use its 32 hexadecimal digits, a dot and the original request ID. Repeating recovery creates another new namespace. Past receipts and uncertain-operation holds survive. Reconcile an uncertain timer with the offline restoration procedure separately.

The host must support both atomic no-replace and exchange renames in the private state directory and in the timer drop-in directory. The helper checks both directories before applying a request. A failed check returns a denial and leaves the timer and its saved state in place.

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

### Manual recovery for the report example

Use this procedure if automatic recovery refuses a changed mapping or the helper executable is unavailable. Substitute the verified names for your target. Work locally as root and keep the polling service stopped until recovery is complete.

1. Stop polling and stop the timer. A service invocation already in progress can finish. Save a private copy of the complete state directory, the two fragments and the drop-in directory before changing them. Record the current enablement, activity and service job. Inspect the baseline locally.

   ```sh
   systemctl stop almanaut-control.service
   systemctl show report.timer -p UnitFileState -p ActiveState -p Triggers
   systemctl show report.service -p ActiveState -p Job -p TriggeredBy
   systemctl stop report.timer
   recovery=$(mktemp -d /root/report-recovery.XXXXXX)
   cp -a /var/lib/almanaut-control /etc/systemd/system/report.timer /etc/systemd/system/report.service /etc/systemd/system/report.timer.d "$recovery/"
   cat "$recovery/almanaut-control/original-report.json"
   stat -c '%n %u:%g %a' /etc/systemd/system/report.timer /etc/systemd/system/report.service /etc/systemd/system/report.timer.d /var/lib/almanaut-control
   sha256sum /etc/systemd/system/report.timer /etc/systemd/system/report.service
   systemctl cat report.timer report.service
   ```

2. Match the baseline’s `Mapping` to these paths and its fragment digests to a trusted local copy. Record its `Enabled`, `Active` and `Schedule`. If the baseline is missing or damaged, recover these settings from the host’s configuration backup or the host owner’s installation records. Inspect unexpected overrides and reconcile changed fragments with the host owner. Locate the verified helper override at `/etc/systemd/system/report.timer.d/90-almanaut-schedule.conf`. Compare its header and directives with the recorded schedule change. If present and verified, move just that file into the private recovery directory. Reload with the timer stopped.

   ```sh
   # Run the move only when the verified helper override exists.
   mv -- /etc/systemd/system/report.timer.d/90-almanaut-schedule.conf "$recovery/"
   systemctl daemon-reload
   systemctl show report.timer -p FragmentPath -p DropInPaths -p Triggers -p TimersCalendar -p TimersMonotonic -p ActiveState
   systemctl show report.service -p FragmentPath -p DropInPaths -p TriggeredBy
   ```

3. Confirm the original effective schedule, the expected oneshot and the stopped timer. Restore the recorded enablement with `systemctl enable report.timer` or `systemctl disable report.timer`. These commands change boot enablement. If the verified `/var/lib/almanaut-control/paused-report` marker exists, move it into the recovery directory. If `Active` was true, run `systemctl start report.timer` during a suitable window. A persistent timer can immediately catch up. If `Active` was false, leave the timer stopped. Check `systemctl show report.timer -p UnitFileState -p ActiveState`, `systemctl list-timers --all report.timer` and the service journal.
4. Keep the claim ledger and clock checkpoint in place. Once the mapping is reconciled, run `almanaut-control -restore report` with polling stopped to verify the local state and release an interrupted claim. If the mapping intentionally changed and the old baseline still prevents recovery, archive only `original-report.json` in the private recovery directory after independently verifying step 3. Run `-restore report` again to clear the hold. Resume polling only after the host owner has verified the installed mapping and original settings.

## Migrate one cron entry

For a daily cron entry such as `0 3 * * * reportuser /usr/local/bin/report`, keep a copy of the original line and inspect its effective environment, working directory, credentials, output handling and run-reporting wrapper. A per-user crontab omits the username column.

1. Adapt the example service to run the same executable in the foreground as `User=reportuser`. Replace the example's `DynamicUser=yes` with the intended account settings. Set the required working directory, arguments and environment locally. Keep the job's reporting and exit-status behavior.
2. Adapt the example timer to `OnCalendar=*-*-* 03:00:00`. Check the host time zone. Choose the missed-run behavior explicitly with `Persistent=`. Validate both units and inspect the calendar with `systemd-analyze calendar`.
3. During a quiet window, check that the old job has finished, disable its single cron line and reload the local units. Enable and start the new timer. Confirm its next activation and its first report. Keep the helper stopped until the schedule and host-local limits have been checked.
4. To revert the migration, restore any controlled settings locally, stop and disable the new timer, confirm the service is idle and restore the saved cron line. This avoids having two schedulers invoke the same payload.

On the timer control page, select an action to review its confirmation before sending it to the helper. If a recent typed host schedule differs from the inventory, **Update the documentation to match the host** updates the inventory schedule only. It does not change the timer on the host. Reload the page if the pairing, observation, or documented schedule changes before the update.
