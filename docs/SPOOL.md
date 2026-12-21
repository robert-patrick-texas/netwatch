# Spool durability contract

The spool is an append-only log of observations on local disk. A probe result
goes to the spool first, then to the database. The spool keeps it until the
database has it.

## Stages

1. **Append.** `Accept` writes one framed record to the log in one write call
   and returns the observation ID at once.
2. **Sync.** A background loop syncs the log to disk once per second (`SyncEvery`).
   The ID is returned before this sync, so the unsynced tail is at risk on a
   power loss.
3. **Database write.** The store inserts the observation. It ignores an ID it
   already has.
4. **Checkpoint.** `Commit` marks the frame as stored. The checkpoint is the
   highest sequence number below which every frame is stored. It moves only when
   frame `checkpoint+1` is stored. The spool writes `checkpoint.json` (write,
   sync, rename, sync the directory) only when the checkpoint moves.
5. **Reclaim.** `Reclaim` drops the frames at or below the checkpoint. It writes
   the frames it keeps to a new file, syncs it, and renames it over the log.

## Defaults

- Capacity: **4 GiB** (`--spool-capacity`, in bytes).
- Spool directory: `<data-dir>/spool`, or `--spool-dir`.
- Headroom: 1 MiB of the capacity stays free (a quarter of the capacity, at
  least 64 bytes, for a small test capacity).

## Failure modes

| Condition | What the code does |
|---|---|
| Database write fails | The frame stays in the spool and the checkpoint stops before it. The daemon retries each minute (`replayPending`), and at start. A replayed observation is added to its 1m bucket (and a compacted 15m bucket) in the same transaction as its row, so it counts once. It is not applied to the alert state. |
| Spool full | `Accept` refuses and sets `full`, `gap` and `degraded`. `full` and `gap` clear when `Reclaim` frees space. `degraded` stays set until the daemon restarts. |
| Write error (disk full) | `Accept` returns the error and sets `degraded`. It cuts any partial frame from the log. The failed record uses no sequence number, so the checkpoint can still move. |
| Log is not a spool | When the first header is neither the `NWSP` magic nor all zeros, `Open` refuses. It leaves the file as it is, for the operator. |
| Torn, zero-filled or bad tail | `Open` cuts the log at the last good frame. A frame that is short, runs past the end of the file, or fails its CRC ends the log. Good frames after a bad one are lost too. `Truncated()` returns the number of bytes cut. |
| Unclean restart | `Open` keeps every good frame. Frames above the checkpoint replay. The daemon logs a warning with the bytes `Open` cut. **Not built:** the daemon does not raise a collector incident for the restart. |
| Checkpoint lost or unreadable | The checkpoint counts as 0, so every frame in the log replays. When the log starts above checkpoint+1 (after a reclaim), the checkpoint restarts just below the first frame. |
| Replay | `Replay` returns the frames above the checkpoint. That includes frames committed out of order before a restart. The store ignores an ID it already has, so a replay adds no row, and no bucket sample, twice. |

## Outage tolerance

Outage time = usable bytes / encoded bytes per second. A restore from an older
backup cannot bring back observations that a reclaim dropped after that backup.

## Format

Each frame is `NWSP`, the sequence number (8 bytes), the payload length
(4 bytes), the JSON payload, and a CRC32 of all that (4 bytes), big-endian.
`Reclaim` rewrites the whole tail: that suits small logs; a large log would need
segment files. Power loss during a sync is not tested.
