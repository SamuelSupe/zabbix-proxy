---
title: Storage & recovery
description: Understand WAL commits, complete backups, state encryption, and recovery across upgrades.
---

The gateway uses a segmented, checksummed WAL with an exclusive writer. The main WAL stores admission, configuration snapshots, and computation state. Six `outbox` directories store category-specific outputs. Local disks must accommodate input, history, trends, backlog, and failures. `max_pending` limits admitted records.

## Commit and recover

| Stage | Durable data |
| --- | --- |
| Admission | Samples, configuration revision, deduplication records, and log cursors are committed before agent acknowledgment. |
| Computation | Output preparations are synced first. The main transaction atomically publishes their references, history, and computation state. |
| Delivery | The gateway commits the appropriate outbox removal after acknowledgment from that destination. |

On restart, the gateway loads its checkpoint and replays later transactions. Only an incomplete frame at the end of the last segment can be truncated. A bad checksum, sequence gap, or missing referenced segment prevents startup or freezes writes. Check the logs and preserve the files. After recovery, check the remaining delivery backlog.

## Backups and versions

Stop writes and copy the whole `state_dir`, including the checkpoint, main WAL segments, and all output directories. Back up the main configuration, imports, credentials, and matching binary. Restore a matching set. The current source uses v28 checkpoints, which older binaries cannot read. Offline `status` can upgrade an old checkpoint, so preserve the original before inspecting a historical backup. Drain or recover early SQLite and official Zabbix Proxy databases using their original software.

Version 1.0.1 can pack multiple items’ history into a single checkpoint frame. Version 1.0.0 cannot read those packed frames. Take a cold backup before upgrading and restore it with the old binary if you roll back.

## State encryption

External secret macros from environment, files, or Vault require `ZABBIX_PROXY_STATE_KEY_FILE`. The file contains a 32-byte hex-encoded key with mode 0600 or 0400. Keep it outside the state directory, readable by the service user. Both replicas of a domain require the same key. Losing it makes encrypted state unrecoverable.

Stop writes and take a full backup before migrating existing state offline. Migrate each replica's local directory separately.

```sh
ZABBIX_PROXY_STATE_KEY_FILE=/path/to/state.key \
  zabbix-proxy encrypt-state -state-dir /path/to/state
```

An interrupted migration can be retried with the same key. Start the service with that environment variable and verify readiness. Treat unencrypted historical backups as credential material.

[WAL format, retention, and fault validation](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/storage.md)
