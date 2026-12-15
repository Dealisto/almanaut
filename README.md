<div align="center">

# Almanaut

**A lightweight, self-hosted homelab inventory & documentation tool.**
*"NetBox for the rest of us."*

[![CI](https://github.com/Dealisto/almanaut/actions/workflows/ci.yml/badge.svg)](https://github.com/Dealisto/almanaut/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Container image](https://img.shields.io/badge/ghcr.io-dealisto%2Falmanaut-2496ed?logo=docker&logoColor=white)](https://github.com/Dealisto/almanaut/pkgs/container/almanaut)

One Go binary · SQLite storage · server-rendered UI · zero client-side JS frameworks

![Almanaut overview with inventory counts, health alerts, services, and port connections](docs/screenshots/dashboard.png)

</div>

Almanaut keeps track of everything in your homelab — machines, services,
networks, certificates, backups, subscriptions, and how they all relate — in
one place, with the operational extras that usually require three more tools:
IPAM, expiry alerts, auto-discovery, a JSON API, and Prometheus metrics.

It is deliberately small: a single binary, SQLite storage, and a server-rendered
UI. Export the inventory as YAML, or create and verify a complete database
snapshot while the server runs; see the [backup guide](docs/export-import.md#complete-backups)
for scheduled snapshots and the external configuration to preserve separately.

> **Status:** stable — **v1.2.1** is the latest release recorded in this
> repository. This README and the guides describe the current source tree,
> including changes under [Unreleased](CHANGELOG.md#unreleased). The `:dev`
> image follows `master`; versioned images contain only their release's changes.
> Before upgrading, read the [backup and rollback guidance](docs/export-import.md#export-format-compatibility).

## Features

**Inventory**

- **Structured network inventory** — logical interfaces and explicit IPv4/IPv6
  allocations, physical topology and reviewed SNMP/LLDP observations.
- **Review before changing inventory** — centralized discovery deviations and
  CSV patch previews with stale-change detection.
- **Backup evidence and health policy** — verified database snapshots, external
  backup run reports and configurable inventory health rules.
- **17 entity types** — hosts, services, networks, domains, certificates,
  backups, hardware, subscriptions, accounts, sites, locations, racks,
  contacts, VLANs, IP reservations, NICs, and ports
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
- **Inventory health report** with fixed audit rules, IPAM conflict detection,
  stale-entity tracking, and **impact analysis**
- **Filter, sort and save views** per user; paginated lists and search, with
  **bulk actions** on the current list page
- **Live checks** — TCP liveness for hosts and services, TLS certificate
  probing, and scheduled discovery runs, all on one scheduled-tasks page
- **YAML export/import** of the whole inventory, plus additive per-entity
  **CSV import**
- **Database backups** — verified live snapshots, optional scheduling and
  retention, a persistent snapshot list, and offline verification commands
- **Dark mode** (System / Light / Dark), Docker `HEALTHCHECK`, multi-arch
  images (`amd64` / `arm64`), distroless non-root container

## Screenshots

Screenshots show the application with a demo inventory.

**Connections** — the record's Connections tab brings physical ports,
relationships, and a neighbourhood graph together (here, a host with its
Proxmox service and nightly backup):

![Host Connections tab showing a linked switch port, a service, and a backup](docs/screenshots/graph.png)

**Dark mode** — a built-in System / Light / Dark switch; System follows your OS:

![Almanaut overview in dark mode](docs/screenshots/dashboard-dark.png)

## Quick start

```bash
docker run --rm -p 8080:8080 -v almanaut-data:/data ghcr.io/dealisto/almanaut:dev
```

Open http://localhost:8080 and log in with the admin credentials printed in the
container log. That is the thirty-second version; the
[installation guide](docs/installation.md) covers Docker Compose, prebuilt
binaries, building from source, the first-login flow, and loading the sample
inventory.

## Documentation

The full documentation lives in [`docs/`](docs/README.md):

| Page | What's in it |
|---|---|
| [Installation](docs/installation.md) | Docker, Compose, prebuilt binaries, from source, first login, sample data |
| [External backup jobs](docs/backup-jobs.md) | Report job outcomes and monitor expected successful runs |
| [SNMP and LLDP](docs/snmp.md) | Configure read-only collection and review inventory changes |
| [Configuration](docs/configuration.md) | Every environment variable, secrets from files, reverse proxy & TLS, the security model |
| [Authentication & access control](docs/authentication.md) | Roles, sessions, login throttling, lockout recovery, TOTP 2FA, reverse-proxy SSO, the audit log |
| [The inventory model](docs/inventory-model.md) | Catalog entity types, sites/locations/racks, NICs & ports, IPAM, custom fields, attachments, history |
| [Lists, saved views & bulk editing](docs/lists-and-views.md) | Filtering and sorting, saved views, bulk actions on list pages |
| [Inventory health](docs/inventory-health.md) | The health report and its audit rules, stale entities, the checks page, impact analysis |
| [Auto-discovery](docs/discovery.md) | Docker / Podman containers, network scan, Proxmox VE, XCP-ng via Xen Orchestra |
| [Podman discovery](docs/podman.md) | Rootful/rootless sockets and container setup |
| [Inventory agent](docs/agent.md) | Installing `almanaut-agent`, what it reports, conflicts and duplicates |
| [Background jobs](docs/background-jobs.md) | The scheduled-tasks page, liveness checks, certificate probing, scheduled discovery |
| [Notifications & integrations](docs/integrations.md) | ntfy & Discord expiry alerts, outbound webhooks, Uptime Kuma sync |
| [Export & import](docs/export-import.md) | Whole-inventory YAML round-trip, additive CSV import |
| [JSON API](docs/api.md) | Tokens and scopes, endpoints, the OpenAPI 3 spec |
| [Monitoring](docs/monitoring.md) | Prometheus metrics, `/healthz`, `/version` |
| [Testing](docs/testing.md) | Go checks, Chromium browser regressions, release validation |

## License

[MIT](LICENSE)
