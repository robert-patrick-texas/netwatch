# Spool durability contract

## Stages (separate events)

1. **Append** — write framed record to log file.
2. **Durable accept** — group `fdatasync` at least once per second while accepting; return observation ID to producer.
3. **Database commit** — store applies observation in a SQL transaction.
4. **Checkpoint** — record highest contiguous committed ID.
5. **Reclaim** — delete/truncate only data ≤ checkpoint.

Unsynced tail (appended but not yet fsynced) is **explicitly at risk**.

## Defaults

- Capacity: **4 GiB** (configurable).
- Separate spool directory supported (`--spool-dir`).
- Headroom reserved for recovery metadata (~1 MiB).

## Failure modes

| Condition | Behavior |
|---|---|
| DB backlog / lock | keep accepting into spool until capacity; surface collector_degraded |
| Spool full | cease durable accept; expose gap; resume when space returns |
| Disk full | same as spool full; health signal independent of target status |
| Spool corruption | refuse accept; require operator recover/reset; last good checkpoint retained |
| Unclean restart | emit collector incident: last trustworthy checkpoint, first trustworthy post-restart time, uncertainty between; do not invent missing count |
| Replay | idempotent by observation ID; rollups/incidents must not double-count |

## Outage tolerance

`usable_bytes / measured_encoded_bytes_per_second` (runtime metric). Temporary outage ≠ restore from older backup after reclaim (data between backup and reclaim is gone).

## M2 implementation

Framed log (`NWSP` + seq + length + payload + CRC32). Contiguous checkpoint advances only when seq `checkpoint+1` is DB-acked. Torn/corrupt tails are truncated on open. Capacity refuse sets `full`/`gap`/`degraded`; `Reclaim` rewrites the file to drop ≤ checkpoint. Power-loss mid-fsync remains unproven.
