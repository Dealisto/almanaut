[← almanaut](../README.md)

# Documentation

These guides describe the current source tree, including changes listed under
[Unreleased](../CHANGELOG.md#unreleased). When running a tagged release, use
the documentation from the same tag; the `:dev` container follows `master`.

| Page | What's in it |
|---|---|
| [Installation](installation.md) | Docker, Compose, prebuilt binaries, from source, first login, sample data |
| [Automations](automations.md) | Track scheduled jobs, review outcomes and manage private script copies |
| [External backup jobs](backup-jobs.md) | Report job outcomes and monitor expected successful runs |
| [SNMP and LLDP](snmp.md) | Configure read-only collection and review inventory changes |
| [Configuration](configuration.md) | Every environment variable, secrets from files, reverse proxy & TLS, the security model |
| [Authentication & access control](authentication.md) | Roles, sessions, login throttling, lockout recovery, TOTP 2FA, reverse-proxy SSO, the audit log |
| [The inventory model](inventory-model.md) | Catalog entity types, sites/locations/racks, NICs & ports, IPAM, custom fields, attachments, history |
| [Lists, saved views & bulk editing](lists-and-views.md) | Filtering and sorting, saved views, bulk actions on list pages |
| [Inventory health](inventory-health.md) | The health report and its audit rules, stale entities, the checks page, impact analysis |
| [Auto-discovery](discovery.md) | Docker / Podman containers, network scan, Proxmox VE, XCP-ng via Xen Orchestra |
| [Podman discovery](podman.md) | Rootful/rootless sockets and container setup |
| [Inventory agent](agent.md) | Installing `almanaut-agent`, what it reports, conflicts and duplicates |
| [Background jobs](background-jobs.md) | The scheduled-tasks page, liveness checks, certificate probing, scheduled discovery |
| [Notifications & integrations](integrations.md) | ntfy & Discord expiry alerts, outbound webhooks, Uptime Kuma sync |
| [Export & import](export-import.md) | Whole-inventory YAML round-trip, additive CSV import |
| [JSON API](api.md) | Tokens and scopes, endpoints, the OpenAPI 3 spec |
| [Monitoring](monitoring.md) | Prometheus metrics, `/healthz`, `/version` |
| [Testing](testing.md) | Go checks, Chromium browser regressions, release validation |

Release notes live in [CHANGELOG.md](../CHANGELOG.md); repository conventions
for contributors are in [CLAUDE.md](../CLAUDE.md).
