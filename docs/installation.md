[← Documentation index](README.md) · [almanaut](../README.md)

# Installation

Every way to get almanaut running: Docker, Docker Compose, a prebuilt
binary, or from source — then the first-login flow and the optional sample
inventory. Every `ALMANAUT_*` variable used below is described in
[Configuration](configuration.md).

## Docker

```bash
docker run --rm -p 127.0.0.1:8080:8080 -v almanaut-data:/data ghcr.io/dealisto/almanaut:1.4.0
```

Open http://127.0.0.1:8080 and log in with the admin credentials printed in
the container log (see [First login](#first-login)).

Images are published to GHCR automatically: `:dev` tracks `master`, and a
tagged release (`vX.Y.Z`) publishes `:X.Y.Z`, `:X.Y`, and `:latest`. Images
are multi-arch (`linux/amd64` and `linux/arm64`).

The container runs as a non-root user (uid `65532`). A fresh named volume (as
above) inherits the right ownership automatically. If you instead bind-mount a
host directory (`-v /host/path:/data`), make it writable by that uid first —
`sudo chown 65532:65532 /host/path` — otherwise the database cannot be created.

## Docker Compose

Drop this into `docker-compose.yml` and run `docker compose up -d`:

```yaml
services:
  almanaut:
    image: ghcr.io/dealisto/almanaut:1.4.0
    container_name: almanaut
    ports:
      - "127.0.0.1:8080:8080"
    volumes:
      - almanaut-data:/data
      # Optional Docker discovery socket; requires matching access permissions:
      # - /var/run/docker.sock:/var/run/docker.sock:ro
    environment:
      # All optional — see docs/configuration.md. A few common ones:
      # ALMANAUT_AUTH_USER: admin        # seeds the initial admin account
      # ALMANAUT_AUTH_PASS: change-me    # seeds the initial admin account
      # ALMANAUT_ENABLE_NETWORK_SCAN: "true"
      # ALMANAUT_NTFY_URL: https://ntfy.sh/my-homelab
      TZ: Etc/UTC
    restart: unless-stopped

volumes:
  almanaut-data:
```

Compose runs in the background. Use `docker compose logs almanaut` to find
the initial password and open http://127.0.0.1:8080 on the same machine.
The image ships its own `HEALTHCHECK`, so `docker compose ps` reports the
container's health directly.

For socket discovery, the container's non-root user must have permission to
connect to the mounted socket; mounting it alone does not grant access. Almanaut
only reads the container list, but `:ro` does not restrict the socket API to
read-only operations. See the [socket access guidance](podman.md#run-almanaut-in-a-container)
for permissions and the distinction between a read-only mount and API access.

## Prebuilt binaries

Each tagged release has a [GitHub Release](https://github.com/Dealisto/almanaut/releases)
with prebuilt, statically linked binaries for Linux, macOS, and Windows
(`amd64` and `arm64`), plus a `checksums.txt`. Download the archive for your
platform, verify it, and run it:

```bash
sha256sum -c checksums.txt --ignore-missing
tar xzf almanaut_1.4.0_linux_amd64.tar.gz
ALMANAUT_DATA_DIR=./data ./almanaut
```

Release channels at a glance:

| Channel | What you get |
|---|---|
| Container `:X.Y.Z` / `:X.Y` / `:latest` | Multi-arch images on GHCR for a tagged release |
| Container `:dev` | Rolling image built from `master` |
| GitHub Release binaries | Versioned archives + checksums for a tagged release |

See [CHANGELOG.md](../CHANGELOG.md) for what changed in each release.

## Upgrading from 1.3.0

1. **Back up first.** Stop Almanaut and copy the entire data directory or
   volume to a separate location. Keep the 1.3.0 binary or image, configuration
   and external secret files. Verify that you can [restore the backup](export-import.md#restore-a-database-backup).
   A YAML export omits users, attachments and operational data.
2. Start 1.4.0 with the same data and settings. Migration
   `0069_software.sql` adds the software table and its index automatically.
   The list starts empty. Existing relationships stay in place.
3. Check `/healthz` and `/version`, sign in and verify your hosts, services
   and connections. Open [Software](inventory-model.md#software) to record
   a version and link it to the hosts and services that use it.

**To roll back**, stop 1.4.0 and keep its data separate. Restore the saved
1.3.0 data into an empty directory or volume, restore the original settings
and start 1.3.0 against that restored copy. Verify login and inventory again.
Changing the image tag alone leaves the migrated database in place. Changes
made after the backup will be absent from the restored copy.

Almanaut 1.4.0 writes [YAML format 6](export-import.md#export-format-compatibility)
and accepts formats 1 through 6. Version 1.3.0 cannot import format 6.

## Upgrading from 1.2.1

These steps cover the earlier move to 1.3.0. After verifying that upgrade,
take a fresh backup and follow [Upgrading from 1.3.0](#upgrading-from-130).

1. Before changing the binary or image, stop the old server and copy its data directory, configuration and external secret files. Keep the matching 1.2.1 binary or image. The first 1.3.0 start migrates SQLite automatically. To roll back, stop the new server and restore the saved directory with the old version.
2. Start 1.3.0 with the existing volume and configuration. Check login, inventory and the dashboard. New YAML exports use format 5. Imports still accept formats 1 through 4. YAML replacement clears operational run history and can require acknowledging protected timer pairings. [Export, import and rollback](export-import.md#export-format-compatibility)
3. Review the Data page CSV preview before applying a batch. Patch preserves omitted fields on matching rows. Existing integrations posting directly to `/import-csv` retain their immediate replacement behavior. [CSV import](export-import.md#preview-and-apply-csv-changes)

The new Automations inventory can track scheduled jobs without controlling their hosts. Configure run reporting and alerts per job. **Host control is off by default.** To opt in, set `ALMANAUT_AUTOMATION_CONTROL=true` on the server, provision the Linux helper with a local allowlist and pair the timer as an administrator. [Automations](automations.md) · [Host setup](automation-control-host.md)

The upgrade also adds logical interfaces and IP allocations, topology views, reviewed discovery changes and optional SNMP/LLDP observations. Existing hosts start with no agent-protected fields. External backup reporting records job outcomes, while scheduled database snapshots back up Almanaut itself. Review health thresholds and configure a snapshot directory if you want scheduled backups. [Inventory health](inventory-health.md) · [External backup jobs](backup-jobs.md) · [Database snapshots](export-import.md#scheduled-database-backups)

## From source

Requires Go 1.26.12 or newer — the version pinned by the `go` directive in
`go.mod`. With the default `GOTOOLCHAIN=auto`, an older Go downloads the right
toolchain itself; with `GOTOOLCHAIN=local` it refuses to build instead.

```bash
go build -o almanaut .
ALMANAUT_DATA_DIR=./data ./almanaut
```

## First login

On first startup, if the user table is empty, almanaut creates one admin
account:

- If `ALMANAUT_AUTH_USER` / `ALMANAUT_AUTH_PASS` are set, it seeds the admin
  with that username/password (username defaults to `admin` if only the
  password is set).
- Otherwise it creates username `admin` with a **random password printed once
  to the server log**, as a banner that looks like this:

  ```
  ========================================================
  Almanaut created an initial admin account.
    username: admin
    password: 7f3kQ9z...
  Log in and change it. This is shown only once.
  ========================================================
  ```

  Copy that password immediately — it is not stored anywhere in recoverable
  form and is never logged again.

## Try it with sample data

Want to see the app populated before entering your own data? This repo ships a
small example homelab with three hosts, services, a software release,
a network, a certificate and a backup. Grab
[`examples/inventory.yaml`](../examples/inventory.yaml), then open **Settings &
data → Import & export** (`/data`). Under **Replace the inventory**, open
**Restore from a YAML file**, upload it, tick the confirmation box, and select
**Import & replace**. After the success message, open **Overview** to explore
the populated inventory and its relationship graphs.

Only load the sample into a fresh, disposable instance. Import replaces the
current inventory and can delete attachments and run history.

---

**See also:** [Configuration](configuration.md) · [Authentication & access control](authentication.md) · [Export & import](export-import.md)
