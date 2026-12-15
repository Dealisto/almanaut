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
