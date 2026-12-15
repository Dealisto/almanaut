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

Almanaut enables SQLite secure deletion on every pooled connection. A script replacement or revocation commits a cleanup request with the change, including revocations caused by inventory edits, deletes and imports. New readers immediately see the committed state. An existing read transaction can still see its original snapshot and delay truncation of the write-ahead log (WAL). The checkpoint yields when a reader or writer blocks it. Inventory saves and script uploads finish after commit. **Disable and delete copy** confirms revocation and shows a pending status while physical cleanup is outstanding.

**Scheduled tasks → Private script database cleanup** checks for work at startup and every minute after a successful pass. A failed pass logs the cause once per outage. Retries start after two minutes, double up to one hour, and resume after restart. The task page shows the latest error and next run. Administrators can trigger a retry after a reader finishes or disk space becomes available.

A one-time rebuild removes possible remnants when upgrading from an unreleased version that already had script storage before migration 0059, even if its copies were deleted. Allow temporary space for a full database rebuild on those versions. Fresh installations and direct upgrades from v1.2.1 or master without script storage skip the rebuild. Completion covers the current SQLite database file and its WAL. Earlier database copies, pre-migration backups, filesystem snapshots and storage-level remnants follow their own retention policy.
