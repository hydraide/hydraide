# Bug: reads during a server shutdown answered "swamp does not exist" for swamps that exist

**Found:** 2026-12-03
**Reporter:** Peter Gebri (Trendizz)
**Affected versions:** server `v3.12.0` (commit `872dc8f`, 2026-05-07) to `v3.19.10`.
**Fixed in:** server `v3.19.11`. Upgrading the server is enough; the Go SDK needs no change.

**Severity:** High for clients that treat a missing swamp as empty. During every server stop,
restart or upgrade, existing data could be read as missing for up to 60 seconds.

---

## Summary

Since `v3.12.0`, `Stop()` first sets the Hydra shutting-down flag, then waits up to 60 s for
gRPC `GracefulStop`. Read RPCs pass the shutdown interceptor during that window. Once the flag is
set, `hydra.IsExistSwamp` returns `ErrorHydraIsShuttingDown`. The gateway checked existence with
the pattern `err != nil || !isExist` and answered as if the swamp did not exist:

| Site | Answer on the shutdown error |
|---|---|
| `checkSwampName` (most reads) | `FailedPrecondition "Swamp does not exist"` |
| Set without create, batch Get, GetByKeys, ShiftByKeys, Delete | empty result / "does not exist" |
| AreKeysExist | `IsExist=false` |

The Go SDK maps `FailedPrecondition` to `ErrCodeSwampNotFound`. Any client that reads "swamp not
found" as "empty" (for example an exclusion list or a "was this already sent" marker) saw existing
data as empty while the server was stopping.

## Fix (`v3.19.11`)

- Errors from the existence check go through `hydraErrorStatus`: the shutdown error becomes
  `codes.Unavailable`, any other error `codes.Internal`. Only a swamp that truly does not exist
  still gets `FailedPrecondition`. The Go SDK (v3.6.0 and later) maps `Unavailable` to
  `ErrCodeConnectionError` and retries with backoff, so reads during a restart now wait instead
  of seeing empty data.
- `hydra.IsExistSwamp` returns a stat error other than "not exist" (permission, I/O) as an error,
  instead of guessing.

## Related fixes in the same release

- **`Uint32SliceDelete` hang (pre-existing, older than v3.12.0):** removing the last values of a
  uint32 slice never returned on swamps with a non-zero write interval or kept in memory. The
  handler held the treasure guard and called `DeleteTreasure`, which waits for the same guard.
  (With a zero write interval `Save` released the guard first, so the call returned, the delete
  ran unguarded, and an emptied last key destroyed the swamp.) The hung call held the system lock and the swamp vigil, so the
  swamp could not flush or close and graceful shutdown could hang. The emptied key is now deleted
  under the guard the handler already holds; a concurrent push can no longer land in between and
  be lost. When this empties the swamp, the swamp is destroyed afterwards (for every write
  interval), with the safe destroy described below, so no empty swamp is left behind.
  A `Uint32SliceDelete` that waited for the guard while another call deleted the key no longer
  re-creates the key without content.
- **Lost write when a delete or shift empties a swamp (pre-existing, at least since `v2.1.1`, the
  oldest tag in this repository, to `v3.19.10`):** when a delete or shift removed the last key,
  the swamp destroyed itself: it stopped new callers, waited for the running ones, then deleted
  its files without checking the count again. A write that started just before the stop (for
  example a `Set` or a slice push) could land during that wait, get a success answer, and be
  deleted with the files. Affected: `Delete` and the expired shift (since at least `v2.1.1`),
  `ShiftByKeys` (since `v3.2.2`), the matching shift with an optional cap (since `v3.17.0`). The
  swamp now checks the count again once the running calls are done: still empty, it is destroyed
  as before; otherwise it closes normally with a flush, and the next call loads it from disk with
  the new value. When a shutdown or an idle close takes over the teardown of such an emptied
  swamp, it removes the swamp too (same count check), so no empty swamp is left on disk. An
  explicit `Destroy` call still deletes the swamp unconditionally.
- **Lost update on swamps with a zero write interval (pre-existing, older than every tagged server
  release in this repository, to `v3.19.10`):** with a zero write interval `Save` writes at once and
  releases the caller's treasure guard on the way; the caller then releases it once more. Guard IDs
  restarted at 1 whenever no one waited, so that second release could drop the guard of the next
  caller of the same key. Two calls then ran on one key at the same time, and the file writer could
  skip a change it had already taken from the write buffer: after a reload a value came back or a
  change was missing. Seen with a `Uint32SlicePush` racing a `Uint32SliceDelete` on one key; any
  concurrent writes to one key of a zero write interval swamp were exposed. Guard IDs are now unique,
  so a second release has no effect.
- **Hang while a swamp waits for its running calls (pre-existing, at least since `v2.1.1` to
  `v3.19.10`):** the last running call of a swamp could finish exactly between the waiter's check
  and its sleep; the wakeup was lost and the waiter slept forever. Affected: `Destroy`, the
  auto-destroy of an emptied swamp, and the calls stuck behind them. Rare, timing-dependent.
- **`Destroy` racing an idle close or a shutdown (pre-existing, at least since `v2.1.1` to
  `v3.19.10`):** `Destroy`/`DestroyBulk` summon the swamp and destroy it in a second step. When the
  idle close (or a shutdown close) took the swamp in between, the destroy ran a second teardown on
  the closed instance: it could delete the files a newly loaded instance of the same swamp was
  using and drop that new instance from the server's swamp list (its later writes lost). Now the
  destroy waits for the close and, if the close kept the data, destroys the freshly loaded swamp.
- **`Delete` with several keys reported a key deleted that stayed on disk:** when the first keys of
  the request emptied the swamp and a racing write kept it alive, the swamp closed mid-request and
  the later keys were deleted only in the closed instance. The swamp is now destroyed (when still
  empty) only after every key of the request is deleted. This came with the safe destroy of this
  release; older versions deleted the swamp files instead (the lost-write bug above).
- **`Uint32SliceDelete` on a key without a uint32 slice:** a failed size read no longer deletes
  the treasure.
- **`Uint32SliceIsValueExist`:** a key that holds no uint32 slice now returns
  `FailedPrecondition` (as `Uint32SliceSize` does) instead of `IsExist=false`.
- Server comments now describe the real drain behaviour: during shutdown only RPCs that already
  hold their swamp, Heartbeat and the telemetry methods are served; new swamp reads get
  `Unavailable`.

## Related fixes in `v3.19.12`

- **A swamp file that could not be read came up as an empty swamp (pre-existing; V1 engine since at
  least `v2.1.1`, V2 engine since `v3.0.0`, to `v3.19.11`):** when the `.hyd` file could not be
  opened (permission, I/O error), had an invalid header, a corrupt block or an entry that does not
  decode, the load only logged the error and the swamp started empty. Reads answered "no data", and
  a write followed by a delete that emptied the swamp deleted the file with all its data. Since
  `v3.19.9` the load repair also rewrote a file in which no valid block was left as an empty file.
  The summon now fails (`codes.Internal`, Go SDK `ErrCodeInternalDatabaseError`), the swamp is not
  kept in memory, and nothing writes to, compacts or deletes the file; every later call tries the
  load again, so a transient error heals by itself. The server logs `swamp files cannot be loaded`
  with the swamp name and path. Torn writes after a crash are still recovered; damage of stored data is
  refused (see the bit rot entry below). An explicit `Destroy` of
  such a swamp also fails; remove or restore the file by hand.
- **A write could be lost when a swamp closed under it (pre-existing, at least since `v2.1.1` to
  `v3.19.11`):** a close only waited for the running calls when a delete had emptied the swamp. Any
  other close flushed at once, so a write that took the swamp just before the close and saved
  during the flush landed in the closed instance: acknowledged, never on disk. In practice this hit
  the shutdown (a call that outlived the gRPC drain) and closes that run right after a call took
  the swamp. Every close now waits for the running calls before its flush. During shutdown the
  wait ends 30 s after the swamp shutdown starts; a call that still holds a swamp then is logged
  with the swamp name, and the swamp is flushed anyway (everything saved so far is kept; only a
  save that call makes afterwards is lost, as before).
- **The count of running calls on a swamp could go below zero (pre-existing, at least since
  `v2.1.1` to `v3.19.11`):** the expired shift, `ShiftByKeys` (since `v3.2.2`) and the matching
  shift (since `v3.17.0`) released the caller's running-call mark inside the swamp when they
  emptied it, and the handler released it again. From `v3.19.3` to `v3.19.10` a second emptying
  call could drop another, still running write from the count while the first destroy waited for
  it, so the destroy could delete that write with the files; in `v3.19.11` the extra release only
  reached an instance that was already torn down. Each call now releases its mark exactly once (the
  handler destroys the emptied swamp after its release), and the count never goes below zero; a
  release without a matching start is logged with a stack trace.
- **A swamp opened while the server stopped stayed open, its writes were never saved (pre-existing,
  at least since `v2.1.1` to `v3.19.11`):** a call checked the shutdown flag only when it started.
  A call that passed that check just before the stop began and opened its swamp after the stop's
  close pass left the swamp open when the stop returned. Writes acknowledged into it within the
  write interval, and keys removed from it by `ShiftByKeys`, were never flushed: after the restart
  the writes were missing and the removed keys were back. Opening a swamp is now refused once the
  stop has begun (`codes.Unavailable`, the SDK retries), and the stop waits for every swamp that
  was already being opened and closes it with a flush, inside the same shutdown budget. An opening
  that fails (also with a panic) ends its wait at once, so it never holds the stop up.
- **Data race when the server stop began (pre-existing, at least since `v2.1.1` in the swamp
  shutdown, since `v3.12.0` at the start of the server stop, to `v3.19.11`):** dropping the event
  and info subscribers replaced the subscriber maps while running calls read them. The maps are
  now cleared in place.
- **A write racing a delete and a re-create of the same key could be lost (pre-existing, at least
  since `v2.1.1` to `v3.19.11`; `PatchTreasures` since `v3.11.0`):** a write looks the key's
  treasure up and then waits for its lock. When another call deleted the key meanwhile (for example
  a `Uint32SliceDelete` that removed the last values) and a third call created the key again, the
  waiting write changed the old, already removed treasure: a `Uint32SlicePush` or an increment was
  missing from the stored value, a `Set` answered with success but the other call's value stayed,
  and a `PatchTreasures` without create answered `KEY_NOT_FOUND` for an existing key. Affected:
  `Set`, `Uint32SlicePush`, every `Increment*`, `PatchTreasures`. The write now checks, once it
  holds the lock, that the treasure is still the stored one, and otherwise starts over with the
  stored one. If the key is replaced again on every one of 1000 attempts, `Set` and
  `Uint32SlicePush` fail. When the call has not written anything yet the code is
  `codes.ResourceExhausted`, which the Go SDK client retries. When it already wrote other keys (a
  `Set` keeps the keys before that key, a push writes the other keys) the code is `codes.OutOfRange`,
  which the client does not retry, because repeating the call would write those keys a second time;
  the Go SDK reports it as `ErrCodeUnknown`. The message names the key and says what was written.
  The same holds for a `Set` or `Delete` over several swamps when a later swamp cannot be opened
  (the server is stopping, or the swamp kept closing) after an earlier swamp was already written:
  the call now fails with `codes.OutOfRange` and names that swamp, instead of a code the client
  repeats the whole call on.
- **An in-memory swamp could lose a write that raced a delete of its last key (pre-existing, at
  least since `v2.1.1` to `v3.19.11`):** the delete removes the emptied swamp. A write that started
  just before could land while it waited for the running calls; until `v3.19.10` the swamp was
  destroyed anyway, and in `v3.19.11` it was closed instead, which keeps the write for a swamp on
  disk but drops the whole content of an in-memory swamp. An in-memory swamp that is no longer
  empty is now not removed at all: it stays open and keeps the write.
- **A value equal to its type's zero value lost its type after a reload (pre-existing, since the
  first open-source release `2.0.7` to `v3.19.11`, V1 and V2 engines):** a treasure holding `0` in
  any integer or float type, `false`, an empty string, an empty byte slice or an empty uint32 slice
  was written to disk without its value (gob leaves zero values out of a record), and after the
  swamp closed and loaded again it came back as a void treasure: the key existed, but `Get` returned
  no typed value, a value filter such as "counter == 0" no longer matched, and in a value-ordered
  index the key had no value to sort by. An increment still worked (it treats a void value as 0). New
  writes now keep the type and the zero value. Records written by older versions load exactly as
  before: a zero that an older version already dropped cannot be recovered and stays void until the
  key is written again. Downgrading stays possible: older servers read the new records and see the
  zero values as void, as they always did.

- **A request whose handler panicked answered success (pre-existing, since the first open-source
  release `2.0.7` to `v3.19.11`):** the gateway handlers caught a panic, only logged it and returned
  an empty answer with OK, so the client took a write that stopped midway (possibly half applied)
  as done, and a stream that broke off as complete. A panic in the few calls without that catch
  (`Heartbeat`, the telemetry calls) stopped the whole server. Every call, single and streaming,
  now answers a panic with `codes.OutOfRange` and the message "internal panic in <method>: ...;
  the request may be partly applied, do not repeat it blindly". The Go SDK client does not repeat
  it and reports it as `ErrCodeUnknown`; the server logs the stack trace as before.

- **A V1 swamp with a dangling link or a chunk removed during the load came up empty (in the
  `v3.19.12` load fix above, unreleased):** the per-file open error looked like a missing swamp
  folder. Only a missing folder is an empty swamp now; any per-file error refuses the swamp.
- **A damaged stored block was dropped silently (pre-existing, `v3.19.9` to `v3.19.11`):** when a
  complete block failed its checksum (bit rot) and other blocks still held live keys, the load
  skipped that block and rewrote the file without it, so older values or deleted keys could come
  back. Such a swamp is now refused like an unreadable one. Only bytes that a crash during a write
  leaves behind (zeros, a cut block, a block header whose body never reached the disk) are still
  dropped. An operator can recover a refused swamp deliberately with `v2.SalvageFile`, which keeps
  a backup and lists what it dropped; nothing runs it automatically.
- **Compaction dropped a damaged stored block silently (pre-existing, `v3.19.9` to `v3.19.11`;
  earlier versions not checked):**
  the compaction on close, `CompactSwamp`, `hydraidectl compact` and the V2 format migration
  rewrote a file from the blocks they could read and skipped a block that failed its checksum,
  so older values or deleted keys could come back. They now refuse to rewrite such a file: it
  stays as it is, the server logs the damaged region, `CompactSwamp` fails with `Internal`, and
  the hydraidectl commands list the file as failed and continue with the others. Writes keep
  working until the next load, which refuses the swamp.
- **Two crash leftovers locked a swamp for good (in the `v3.19.12` load fix above, unreleased):** a
  first block whose header reached the disk with a zero-filled body (power loss on XFS/ext4), and a
  new file cut between its header and its swamp name. Both hold no data and now load as an empty
  swamp; the cut-name file is recreated on the first write.
- **Lost write on swamps with a zero write interval when flushes overlapped (pre-existing, at least
  since `v2.1.1`, the oldest tag in this repository, to `v3.19.11`):** with a zero write interval
  every save writes to disk at once, from its own call. Two such writes could run side by side and
  reach the file in the other order than they took their changes: a delete of a key written after
  the key's new value. The value stayed correct in memory, so nothing showed until the swamp was
  closed (idle close, shutdown, explicit close) and loaded again: the acknowledged value was gone, or
  a write that should have updated the key reported it as new. The writes of one swamp now run one
  after the other; a save still returns only once its change is on disk.
- **Two live copies of one swamp after a close (pre-existing, at least since `v2.1.1` to
  `v3.19.11`):** the guard that lets only one call load a swamp at a time could let two calls in at
  once when several calls asked for a swamp that had just closed (idle close, explicit close, a
  restart). Both loaded the swamp and both used their own copy. Writes into one copy were
  acknowledged and later missing; a delete that emptied one copy removed the swamp's file and folder
  under the other, whose next flush then failed with `cannot initialize swamp file writer ... no such
  file or directory` and lost its changes, and deleted keys could come back. Any write interval was
  affected; most likely under many concurrent calls to one swamp. The guard is fixed, and a writer
  now recreates a missing folder before it creates the swamp file.
- **Data race at shutdown (pre-existing, at least since `v2.1.1` to `v3.19.11`):** marking the
  server as shutting down replaced the subscriber lists while running calls read them. No data loss
  was seen from it; the lists are now cleared in place.
- **Go SDK `ProfileSaveBatch`: one swamp the server could not open stopped the whole batch
  (pre-existing, since the SDK `v3.0.0` `ProfileSaveBatch`):** the server's delete step stops at the
  first such swamp after deleting the stale fields of the earlier ones, and the SDK then returned an
  error and saved none of the profiles. The failing swamp is now reported through the iterator and
  not saved; every other swamp is cleaned up and saved. Needs the SDK patch release.
- **Reads in value order came back out of order after writes (pre-existing, since the first
  open-source release `2.0.7` to `v3.19.11`):** a value index (reads ordered by value, for example
  `CatalogReadMany` with a value index, and the matching shift) is built on the first read and then
  kept up to date by every write. That upkeep had three gaps. A key inserted after the build was
  sorted as an int64, so for every other value type (uint8 to uint64, int8 to int32, float32,
  float64, string) it stayed at the end of the order until the swamp was loaded again. A new value
  of an existing key (`Set`, every `Increment*`) was never re-sorted, for int64 too, and a changed
  update or creation time of an existing key left the key at its old place in the update-time or
  creation-time order (a key that got its first update time after the build was missing from that
  order). A read with a second value type on the same swamp got the first type's order. In
  addition, from `v3.17.0` the matching shift by a uint8, uint16, uint32, uint64, int8, int16,
  int32 or float32 value index failed with "beacon not available". Stored data was never affected;
  only the order (and, for the shift, which keys it took) was wrong. Each value type now has its own
  index, sorted with its own type; a new or changed key is filed in order (a write that keeps the
  key's value or time leaves the index alone), and the shift works with every value type. Every
  whole-index sort (the build, an insert, the expiration re-file) now reads each key's value or time
  once and sorts that copy, so a write changing a value during the sort can no longer misplace other
  keys.
- **A value index over keys without a value of its type had no order, and the int64 index grew on
  every read (pre-existing, since `2.0.7` to `v3.19.11`):** a key whose value is empty (void: for
  example a zero that an older server lost, see the zero-value fix above, or a write with an empty
  value) or of another type broke the value order. On an int64 index the order was never built: every
  read returned the keys unsorted and added the whole swamp to the index again, so the server's memory
  grew with every read until the swamp closed. On every other value type such keys could scramble the
  whole order. Such keys now sort before every value in ascending order and after every value in
  descending order (where a lost 0 or "" of an unsigned or string value would be), and the index no
  longer grows.
- **A write with an empty value kept the old value (pre-existing, since `2.0.7` to `v3.19.11`):** a
  catalog `Save` whose value field is empty and tagged `omitempty` sends an empty (void) value; over a
  key that held a value, the server kept the old value, in memory and on disk, and reads returned it.
  The key is now empty after such a write. A value field without `omitempty` was not affected (the SDK
  sends its typed zero).
- **Expiration-time and delete upkeep could corrupt the index being built (pre-existing; the
  expiration case since `v3.13.0`, the delete case since `2.0.7`, to `v3.19.11`):** a change of a key's
  expiration time or a delete that ran while the first read built an index could leave the descending
  index with only that key (reads in descending expiration-time order returned one key), or keep a
  deleted key in it. Both now wait for the build. Stored data was never affected.
- **A panic in a `DestroyBulk` worker stopped the server (pre-existing, since `2.0.7` to `v3.19.11`):**
  the targets ran on worker goroutines without a recover. Such a panic is now counted as a failed
  target and the server keeps serving.

## What users should do

Upgrade the server to `v3.19.11`. No SDK upgrade and no data repair are needed: the bug changed
answers, not stored data. If your application wrote data based on a wrong "empty" answer during
a past restart (for example re-sending something it thought was not yet sent), that has to be
checked in the application.
