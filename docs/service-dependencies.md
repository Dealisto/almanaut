[← Documentation index](README.md)

# How to document which services run on each homelab host

A list of container names tells you where to look when a service is down.
Before a reboot, you need the reverse lookup. If you stop a physical host,
which VMs and services will go with it?

Start with one service and record each layer between it and the hardware.
In the [sample inventory](../examples/inventory.yaml), Jellyfin runs on
`docker01`, a VM on the physical host `pve`.

## Try the lookup without touching a real host

1. Start an **empty, disposable instance** of Almanaut 1.4.0 and
   [load the sample YAML](installation.md#try-it-with-sample-data).
   **Import replaces the inventory.** Use a fresh data directory or volume.
2. Open **Hosts**, select **docker01** and open **Connections**. Look for
   the direct links to Jellyfin, the PostgreSQL service, the PostgreSQL 18.0
   software record and the host `pve`.
3. Open **Impact analysis** (`/impact`). Under **If this is down**, select
   the host `pve` and choose **Show impact**. This reads the inventory.
   It won't send a command to the host.
4. Look for `docker01`, Jellyfin, PostgreSQL and PostgreSQL 18.0. Now select `docker01`
   instead. Both services still appear. The physical host disappears because
   it can keep running when its guest stops.

## Find a missing dependency

The sample also lists Nginx Proxy Manager at the VM's address. Jellyfin is
exposed through that proxy, but the sample has no **runs on** link from the
proxy to the VM. This is why the proxy is missing from the host's impact list.
An address alone cannot establish where a process runs.

In the disposable instance, assume you have confirmed the proxy runs on
`docker01`. As an editor or administrator, open **Manage relationships**
from **Connections**. The first two rows below already exist. Add only the
third using **From**, **Kind**, **To** and **Add relationship**.

| From | Kind | To |
|---|---|---|
| Service Jellyfin | runs on | Host docker01 |
| Host docker01 | runs on | Host pve |
| Service Nginx Proxy Manager | runs on | Host docker01 |

Run the lookup for `pve` again. Nginx Proxy Manager should now appear.
Select the proxy itself to see Jellyfin as a dependent through **exposed via**.

## Repeat before maintenance

- Confirm placement against the hypervisor or container runtime. Review
  [discovery results](discovery.md) and update links when a service moves.
- Read each relationship left to right. The service **runs on** the VM.
  Impact analysis follows that statement backwards, from the VM to its users.
- Check [backup job reports](backup-jobs.md) separately. A **backed up by**
  link records recovery information and does not count as a runtime dependency.
- Use the [impact list](inventory-health.md#impact-analysis-impact) as a
  checklist. Missing links can hide outages, and redundant instances can
  keep a service available. Verify affected services after maintenance.
