# Almanaut

**Which services will go down if you reboot a host?** Almanaut is a self-hosted
homelab inventory and documentation tool. Link services to their hosts, networks,
certificates and backups, then follow those links before making a change.

## Quick start

```bash
docker run --rm \
  -p 127.0.0.1:8080:8080 \
  -v almanaut-data:/data \
  ghcr.io/dealisto/almanaut:1.4.0
```

Open http://127.0.0.1:8080 on the same machine. On a fresh volume, sign in as
`admin` with the password printed once in the container log, then change it.
The [installation guide](docs/installation.md) covers Docker Compose, prebuilt
binaries, building from source, first login and sample data.

![Almanaut overview with demo inventory counts, health alerts, services and port connections](docs/screenshots/dashboard.png)

[Trace a service through a VM to its host](docs/service-dependencies.md) ·
[Documentation](docs/README.md) · [Contributing](CONTRIBUTING.md)

[![CI](https://github.com/Dealisto/almanaut/actions/workflows/ci.yml/badge.svg)](https://github.com/Dealisto/almanaut/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Container image](https://img.shields.io/badge/ghcr.io-dealisto%2Falmanaut-2496ed?logo=docker&logoColor=white)](https://github.com/Dealisto/almanaut/pkgs/container/almanaut)

Almanaut runs as one lightweight Go binary with SQLite storage, a server-rendered
UI and no client-side JavaScript framework. It also tracks subscriptions and
includes IP address management (IPAM), expiry alerts, auto-discovery, a JSON API
and Prometheus metrics.

Export the inventory as YAML, or create and verify a complete database
snapshot while the server runs. See the [backup guide](docs/export-import.md#complete-backups)
for scheduled snapshots and the external configuration to preserve separately.

> **Upgrading to 1.4.0?** Back up your database first. Read the
> [upgrade guide](docs/installation.md#upgrading-from-130) and
> [release notes](CHANGELOG.md) before starting the new version.

## Features

**Inventory**

- **Structured network inventory** — logical interfaces and explicit IPv4/IPv6
  allocations, physical topology and reviewed SNMP/LLDP observations.
- **Review before changing inventory** — centralized discovery deviations and
  CSV patch previews with stale-change detection.
- **Backup evidence and health policy** — verified database snapshots, external
  backup run reports and configurable inventory health rules.
- **21 entity types** — hosts, services, [software](docs/inventory-model.md#software), networks, domains, certificates,
  backups, hardware, subscriptions, accounts, sites, locations, racks,
  contacts, VLANs, IP reservations, NICs, ports, logical interfaces, IP addresses, and automations
- **Relationships & a neighbourhood graph** on every detail page (a service
  *runs on* a host, *is backed up by* a backup, *administered by* a contact…)
- **Global search** across every entity type, tags, and custom-field values
- **Dashboard** with a "needs attention" panel, inventory summary, and recent
  activity
- **Custom fields** — add your own typed fields (text, number, bool, date) to
  any entity type
- **Attachments** — upload files (manuals, invoices, configs) to any entity
- **Tags** on everything, **journal** notes, and an automatic field-level
  **change history** per entity plus a global `/history` feed

**Networking & physical layout**

- **IPAM** — per-network usage, capacity, next-free IP, VLANs, and named IP
  reservations (DHCP pools, reserved blocks)
- **Sites → locations → racks** hierarchy, with a rendered **U elevation** for
  each rack showing its occupants at their positions
- **NICs & ports** — record which switch port each machine is cabled to
- **Physical topology** — explore recorded cables by device, rack or site,
  follow connected peers, and export the view as SVG

**Automation & integrations**

- [Scheduled automations](docs/automations.md) with run history, reporting deadlines, opt-in alerts and private script copies.

- **Auto-discovery** from Docker / Podman (via the socket), a network subnet scan,
  Proxmox VE, and XCP-ng via Xen Orchestra — review and import without
  overwriting manual records
- **Multiple discovery sources** with independent schedules, persistent source
  identities that survive renames, reviewed field updates and replacement
  identities, and a summary after each engine import
- **Inventory agent** — report Linux host facts with `almanaut-agent`, preserving
  manually maintained fields, with optional protection for IPs, OS, CPU, RAM
  and disk while observed values remain visible
- **Expiry notifications** via [ntfy](https://ntfy.sh) and/or Discord for
  certificates, warranties, and renewals
- **Outbound webhooks** — signed HTTP payloads on entity create/update/delete,
  with persistent retries that survive restarts
- **Uptime Kuma sync** — one-way sync of your services to Kuma HTTP monitors
- **Read-write JSON API** with pagination, per-user scoped tokens, optional
  token expiry and guided rotation, a built-in reference, and an OpenAPI 3 spec
- **Prometheus `/metrics`** endpoint

**Operations**

- **Mandatory login** with **role-based access control** (admin / editor /
  viewer), per-username login throttling, and session-cookie auth
- **TOTP two-factor authentication** with single-use recovery codes,
  **reverse-proxy SSO**, and an **authentication audit log**
- **Inventory health report** with configurable audit rules, IPAM conflict detection,
  stale-entity tracking, and **impact analysis**
- **Filter, sort and save views** per user; paginated lists and search, with
  **bulk actions** on the current list page
- **Live checks** — TCP liveness for hosts and services, TLS certificate
  probing, and scheduled discovery runs, all on one scheduled-tasks page
- **YAML export/import** of the whole inventory, plus per-entity
  **CSV import with patch or replacement previews**
- **Database backups** — verified live snapshots, optional scheduling and
  retention, a persistent snapshot list, and offline verification commands
- **Dark mode** (System / Light / Dark), Docker `HEALTHCHECK`, multi-arch
  images (`amd64` / `arm64`), distroless non-root container

## Screenshots

Screenshots show the application with a demo inventory.

**[Software](docs/inventory-model.md#software)** — keep one record per version.
Select hosts under **Installed on** and services under **Used by**. In the
[sample inventory](examples/inventory.yaml), PostgreSQL 18.0 runs on
`docker01` and the PostgreSQL service depends on it.

![Editing PostgreSQL 18.0 with docker01 and the PostgreSQL service selected](docs/screenshots/software.png)

**Connections** — open a VM to see its host, services and software together.

![Connections for docker01 with its host pve, Jellyfin and PostgreSQL](docs/screenshots/graph.png)

**Dark mode** — a built-in System / Light / Dark switch; System follows your OS:

![Almanaut overview in dark mode](docs/screenshots/dashboard-dark.png)

## Documentation

The full documentation lives in [`docs/`](docs/README.md):

| Page | What's in it |
|---|---|
| [Installation](docs/installation.md) | Docker, Compose, prebuilt binaries, from source, first login, sample data |
| [Automations](docs/automations.md) | Track scheduled jobs, run reports and optional timer control |
| [External backup jobs](docs/backup-jobs.md) | Report job outcomes and monitor expected successful runs |
| [SNMP and LLDP](docs/snmp.md) | Configure read-only collection and review inventory changes |
| [Configuration](docs/configuration.md) | Every environment variable, secrets from files, reverse proxy & TLS, the security model |
| [Authentication & access control](docs/authentication.md) | Roles, sessions, login throttling, lockout recovery, TOTP 2FA, reverse-proxy SSO, the audit log |
| [The inventory model](docs/inventory-model.md) | Software versions, sites/locations/racks, NICs & ports, IPAM, custom fields, attachments, history |
| [Lists, saved views & bulk editing](docs/lists-and-views.md) | Filtering and sorting, saved views, bulk actions on list pages |
| [Inventory health](docs/inventory-health.md) | The health report and its audit rules, stale entities, the checks page, impact analysis |
| [Auto-discovery](docs/discovery.md) | Docker / Podman containers, network scan, Proxmox VE, XCP-ng via Xen Orchestra |
| [Podman discovery](docs/podman.md) | Rootful/rootless sockets and container setup |
| [Inventory agent](docs/agent.md) | Installing `almanaut-agent`, what it reports, conflicts and duplicates |
| [Background jobs](docs/background-jobs.md) | The scheduled-tasks page, liveness checks, certificate probing, scheduled discovery |
| [Notifications & integrations](docs/integrations.md) | ntfy & Discord expiry alerts, outbound webhooks, Uptime Kuma sync |
| [Export & import](docs/export-import.md) | Whole-inventory YAML round-trip, CSV patch and replacement previews |
| [JSON API](docs/api.md) | Tokens and scopes, endpoints, the OpenAPI 3 spec |
| [Monitoring](docs/monitoring.md) | Prometheus metrics, `/healthz`, `/version` |
| [Testing](docs/testing.md) | Go checks, Chromium browser regressions, release validation |

## License

[MIT](LICENSE)
