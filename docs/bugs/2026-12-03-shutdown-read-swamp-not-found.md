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
  be lost. Behaviour change: emptying the last key this way no longer destroys the swamp (on
  zero-write-interval swamps it used to); the empty swamp stays and closes normally when idle.
  A `Uint32SliceDelete` that waited for the guard while another call deleted the key no longer
  re-creates the key without content.
- **`Uint32SliceDelete` on a key without a uint32 slice:** a failed size read no longer deletes
  the treasure.
- **`Uint32SliceIsValueExist`:** a key that holds no uint32 slice now returns
  `FailedPrecondition` (as `Uint32SliceSize` does) instead of `IsExist=false`.
- Server comments now describe the real drain behaviour: during shutdown only RPCs that already
  hold their swamp, Heartbeat and the telemetry methods are served; new swamp reads get
  `Unavailable`.

## What users should do

Upgrade the server to `v3.19.11`. No SDK upgrade and no data repair are needed: the bug changed
answers, not stored data. If your application wrote data based on a wrong "empty" answer during
a past restart (for example re-sending something it thought was not yet sent), that has to be
checked in the application.
