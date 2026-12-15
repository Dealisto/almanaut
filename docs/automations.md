# Automations

Use **Infrastructure → Automations** to document a scheduled job. Select its host and scheduler, describe the schedule in its original notation, and record whether the job is enabled. A script path is a label for operators. The Connections tab links a job to services, hosts and backup records.

Set an expected interval in minutes, including enough margin for execution and reporting. Open the record's run history to inspect individual outcomes. A start report marks a run as running. A terminal report records success or failure. Monitoring uses elapsed time, including across daylight-saving changes. An expired reporting window can flag a job even when its host is offline. Enable alerts on the automation and configure a notification destination to receive incidents. [Run reporting examples](automation-reporting.md)

## Private script copies

From an automation’s detail page, an administrator can open **Private script copy**, acknowledge the privacy warning and enable viewing. Scripts can contain secrets. All Almanaut administrators and anyone who can read a full SQLite backup can access uploaded copies. Review both script contents and backup access before enabling. The page displays a per-automation upload credential once. Keep it in a file readable only by the uploader. Disabling viewing deletes the stored copy and revokes its credential. Existing backups retain their contents.

To upload the file from its host, use HTTPS. Put the credential in a private curl configuration file using `header = "Authorization: Bearer <upload-credential>"`. Record the capture time when reading the file. Use an immutable local copy if the file may change during transfer.

```sh
curl --config "$UPLOAD_CONFIG" --fail --silent --show-error --max-time 5 \
  -X PUT -H 'Content-Type: text/plain' -H "X-Captured-At: $(date -u +%FT%TZ)" \
  --data-binary @"$SCRIPT_COPY" "$ALMANAUT_URL/api/automations/$AUTOMATION_ID/script"
```

The endpoint accepts up to 64 KiB of UTF-8 text. A successful upload returns 204. Retrying the same capture is safe. An earlier capture or conflicting copy for the same instant returns 409. A disabled, revoked or mismatched credential returns 401. The credential cannot retrieve the copy or access inventory. The administrator's viewer displays escaped text, its capture time in UTC and its SHA-256 digest. Compare these with the host file to determine freshness.

Inventory export, search, history, notifications and webhooks exclude copies. A full database backup includes the copy and its hashed credential. Inventory replacement, deleting the automation or changing its host or documented script path revokes access and removes the stored copy. Almanaut never reads the documented path and has no editor for script code.

Almanaut enables SQLite secure deletion on every pooled connection. Disabling or replacing a copy, changing its identity, deleting its host or automation, and replacing inventory commit the change before truncating the write-ahead log (WAL). New readers immediately see the committed state. An existing read transaction can still see its original snapshot and prevent truncation. A pending-cleanup response means the inventory or script change committed. Check **Scheduled tasks → Private script database cleanup** before repeating it.

The cleanup task runs at startup and retries every minute. An administrator can also run it from Scheduled tasks after a long reader or writer finishes. The first pass after migration 0059 rebuilds the live database with `VACUUM` to remove remnants retired by older versions. Allow temporary free space for a full database rebuild. Completion covers the current SQLite database file and its WAL. Earlier database copies, pre-migration backups, filesystem snapshots and storage-level remnants are outside that guarantee and follow their own retention policy.

## Control a systemd timer

Host control is disabled by default. Enable it with `ALMANAUT_AUTOMATION_CONTROL=true`, then open the systemd automation as an administrator and pair it with the target ID provisioned on its host. Store the one-time polling credential in the configured private token file. Each credential belongs to one automation. Cron and Proxmox jobs support tracking only. [Host setup, supported timers and offline recovery](automation-control-host.md)

The host polls Almanaut and reports its observed state, including the effective schedule, time zone and next and last activation when available. Compare these with the documented inventory. Check the last observation time before making a decision. A queued request can expire while the host is offline. If delivery occurred just before a disconnect, inspect the host before requesting a second run.

Confirm each action on the control page. **Run now** starts the mapped service subject to the host’s overlap and rate limits. **Pause** prevents future activations across reboot. A confirmed pause suppresses missing-report alerts for that automation. After five minutes without a new timer observation, the inventory shows the last confirmation time. If alerts are enabled, each destination receives one helper-silence alert until a fresh observation rearms it. Reported failures still alert during a pause. **Resume** reactivates the timer. Once the helper reports that the pause ended, the server allows a full expected reporting interval for the next run. Earlier runs remain in history. Further active observations keep the same deadline. With a persistent calendar timer, systemd can trigger a missed run on reactivation. [systemd.timer](https://www.freedesktop.org/software/systemd/man/latest/systemd.timer.html)

**Change schedule** accepts an interval in minutes, a daily local time or a set of weekdays and a local time. The host further restricts the permitted actions, schedule forms and bounds. Calendar times follow the host’s time zone and its daylight-saving transitions. If the host cannot verify that the first activation is safely in the future, it refuses the change and keeps the current schedule. Use the observed next activation to check the effect. Each request and outcome is recorded with its administrator in history.

The host keeps its installed schedule during a server outage. Revoking a pairing prevents further authorized polls. It cannot cancel a host action already delivered. A compromised Almanaut instance could spend the permissions configured on the host, falsify its own history, or suppress results. Keep each local allowlist limited to the work the host owner intends to delegate. A full database snapshot contains control grants and pending requests; isolate restores, revoke restored grants and review requests before reconnecting helpers.
