# Spool durability contract

The spool is an append-only log of results on local disk. A result goes to the
spool first, then to the database. The spool keeps it until the database has it.

## Stages

1. **Append.** `Accept` writes one framed record to the log in one write call.
2. **Sync.** A background loop syncs the log to disk once per second (`SyncEvery`).
   `Accept` returns before this sync, so the unsynced tail is at risk on a power
   loss.
3. **Record.** The scheduler stores the result in the database, with all that it
   changes: its row, its 1-minute bucket, the alert state, the incident and the
   notices. This is one transaction, and it is on disk before the next stage
   (SQLite runs with `synchronous=FULL`; PostgreSQL syncs each commit by default).
4. **Checkpoint.** `Commit` marks the frame as stored. The checkpoint is the
   highest sequence number below which every frame is stored. It moves only when
   frame `checkpoint+1` is stored. The next sync writes it to `checkpoint.json`
   (write, sync, rename, sync the directory).
5. **Reclaim.** `Reclaim` drops the frames at or below the checkpoint. It copies
   the rest to a new file, syncs it, and renames it over the log. It runs each
   hour, and when the log is full and at least half of it is stored. The disk
   needs room for the copy.

A result counts once. Only a result that is new in the database changes
anything, so a crash between two stages gives the result again and does no harm.

## Defaults

- Capacity: **4 GiB** (`--spool-capacity`, in bytes).
- Spool directory: `<data-dir>/spool`, or `--spool-dir`.
- Headroom: 1 MiB of the capacity stays free (a quarter of the capacity, at
  least 64 bytes, for a small test capacity).

## While the database is down

- **The checks go on,** with the last monitors, groups and targets that the daemon
  read. It reads them five times a second. A daemon that starts while the database is down exits. One that finds the
  locks of another session waits for up to 90 seconds, and then exits. PostgreSQL ends
  the locks of a daemon that is gone, for example with its host, after 60 seconds.
- **A database that hangs counts as down.** A result waits 15 seconds for it at most, and
  each other write 30 seconds.
- **The results wait in the spool.** The daemon tries the oldest ones at its start,
  and then every 10 seconds.
- **The results of a monitor stay in order.** A new result waits behind the older
  ones of its monitor.
- **Check now gets an error.** It is a 500 while the database cannot be read, and no
  check runs. It is a 503 when the check ran and its result waits in the spool.
- **Health and readiness say so.** `database_down` is true in `/api/v1/health`,
  `netwatch_database_down` is 1 in `/metrics`, and `/api/v1/ready` gives 503.
- **A fault that hits some monitors only,** such as a locked row, holds only their
  results.

## What an old result does

A result that waited counts as a new one does, with the time of its check:

- It changes the alert state. An incident opens and ends at the times of the
  results, not at the time of the replay.
- A pause or a maintenance window counts if it covered the time of the check.

**Who gets a notice:**

- **The target is still down.** One notice goes out, with the time the incident
  opened. It waits until all results of the monitor are stored.
- **The target failed and came back while the results waited.** Nobody gets a
  notice. The incident is in the history.
- **People already had a notice, and the target came back.** They get the notice
  of the end. When the target went down again after that, and is still down, they
  get one notice more.

So a monitor gives two notices at most, however long the database was down.

## A result that the database refuses

One bad record must not hold the checkpoint for ever. The scheduler sets it aside:
it writes the record to `rejected.jsonl` in the spool directory, syncs that file,
and commits the frame. A record is set aside only when all of this is true:

- The error does not name a fault of the database. A database that is down, locked,
  read-only, damaged, too slow or out of space never sets a result aside. The
  function `store.Unavailable` decides this from the error code.
- Results of this monitor were refused for 10 minutes or more. A restart starts this
  time again.
- The database refused this record 5 times or more, and stored another result
  before each of these refusals. The other result is of another monitor. When no
  other monitor gives one, a newer result of the same monitor may try after the
  10 minutes.

Until then the newer results of this monitor wait. The other monitors go on.

- Each line of `rejected.jsonl` is one JSON object: `at` (when it was set aside),
  `error` and `observation`. A record can be there twice, and count twice: after a
  crash at the wrong moment, or a restart while an older result still waits.
- The file holds up to **16 MiB**. Then it becomes `rejected.1.jsonl`, in place of the
  one before it. So the last 16 MiB at least are kept, and 32 MiB at most.
- The log names each record once. `spool_rejected` in `/api/v1/health` and
  `netwatch_spool_rejected_total` in `/metrics` count them. The count is in
  `checkpoint.json`, so it stays over a restart.
- A record that was set aside does not count in the history, the availability or the
  alert state.

A result of a monitor that was deleted is dropped at once. It leaves no trace.

## Failure modes

| Condition | What the code does |
|---|---|
| Database write fails | The result waits in the spool, and the checkpoint stops before it. See "While the database is down". `spool_waiting` in health counts the results that wait. |
| Spool full | `Accept` refuses the result. `spool_full`, `spool_gap` and `spool_degraded` are true, and `/api/v1/ready` gives 503. They clear when the spool has room again. |
| Write error (disk full) | `Accept` returns the error and sets `degraded`, until a write works again. It cuts any partial frame from the log. The failed record uses no sequence number, so the checkpoint can still move. |
| The spool took no result, for one of these two reasons | The result goes straight to the database. It is lost when the database does not take it at once, or when an older result of its monitor waits. |
| Sync error | Sets `degraded`, until a sync works again. |
| Log is not a spool | When the first header is neither the `NWSP` magic nor all zeros, `Open` refuses. It leaves the file as it is, for the operator. |
| A second daemon | `Open` refuses a spool that another daemon uses. The lock is on the file `running` in the spool directory. It works on Linux. |
| The disk gives an error when `Open` reads the log | `Open` refuses, and changes nothing. |
| Torn, zero-filled or bad tail | `Open` cuts the log at the last good frame. A frame that is short, runs past the end of the file, or fails its CRC ends the log. Good frames after a bad one are lost too. `Truncated()` returns the number of bytes cut. |
| A frame goes bad while the daemon runs | It is treated as a result that the database refuses. `rejected.jsonl` then holds its ID, its monitor and the error. |
| Unclean stop | `Open` keeps every good frame, and the frames above the checkpoint are recorded. The daemon logs a warning, `unclean_start` in health is true until the next start, and each notification channel gets a `restart` notice: when the last result was written, when the daemon started again, and the bytes that `Open` cut. A channel gets one such notice at most in each hour of the clock. |
| Checkpoint lost or unreadable | The checkpoint counts as 0, so every frame in the log comes back. When the log starts above checkpoint+1 (after a reclaim), the checkpoint restarts just below the first frame. The count of rejected records starts at 0. |
| The clock was set back during an outage | A result that waited and is older than the last one counted goes into the history only. It does not change the alert state. |

## Outage tolerance

Outage time = usable bytes / encoded bytes per second. One result takes about 400
bytes, more with a long message or a spread. A restore from an older backup cannot
bring back results that a reclaim dropped after that backup.

## Limits

- The results that wait are read from disk one at a time. Their index is in memory,
  at about 200 bytes for each.
- `Reclaim` copies all that waits, and `Accept` waits for it. That suits small logs; a
  large log would need segment files.
- The results go into the database one at a time, in one transaction each. SQLite took
  about 300 a second on a server's shared disk.
- Power loss during a sync is not tested.

## Format

Each frame is `NWSP`, the sequence number (8 bytes), the payload length
(4 bytes), the JSON payload, and a CRC32 of all that (4 bytes), big-endian.
