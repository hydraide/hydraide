# Shutdown reads answered as "swamp not found" + related error-as-empty fixes

**Started:** 2026-12-03
**Finished:** —
**Status:** Released as server v3.19.11 (2026-12-04). Phase 5 (live fleet upgrade on hydra) waits: Péter, weekend only.
**Approved by Péter (2026-12-03):** fix everything below and ship it in one server release.
Push, tag/release and the live fleet upgrade each still need Péter's explicit yes at that step.

## Problem

From server **v3.12.0** (commit 872dc8f, 2026-05-07) to **v3.19.10** (latest tag), `Stop()` sets the
Hydra shutdown flag before gRPC GracefulStop (up to 60 s) and lets read RPCs through. During that window
`hydra.IsExistSwamp` returns `ErrorHydraIsShuttingDown`, and `gateway.checkSwampName` (plus six handlers
with the same `err != nil || !isExist` pattern) answered `FailedPrecondition "Swamp does not exist"`,
an empty result, or `IsExist=false`. The Go SDK reads that as not-found / empty. Clients that treat a
missing swamp as "empty" (Trendizz does: exclusion lists, send markers, calendars) saw existing data as
empty during every server restart or upgrade.

## Phase 0: DONE (branch `fix/swamp-exist-error-not-not-found`, not pushed)

- 155d533 `fix(gateway)`: errors from the existence check go through `hydraErrorStatus`
  (shutdown → `Unavailable`, other → `Internal`); a truly missing swamp still gets `FailedPrecondition`.
  Sites: `checkSwampName`, Set without create, batch Get, GetByKeys, ShiftByKeys, AreKeysExist, Delete.
- 33d3250 `fix(gateway)`: `Uint32SliceDelete` no longer deletes the treasure when the slice size read fails.
- 14af301 `test(gateway)`: ShiftByKeys covered.
- Tests: `app/server/gateway/gateway_shutdown_status_test.go` (11 subtests fail on the old code, pass now),
  `gateway_uint32slice_delete_test.go`. Independent review done, verdict correct.
- SDK: no change needed. `Unavailable` maps to `ErrCodeConnectionError` on every read path in
  sdk/go/hydraidego v3.6.0 (what Trendizz uses); the client retries UNAVAILABLE with backoff.

## Phase 1: Uint32SliceDelete deadlock (HIGH, pre-existing)

- [x] 1.1 Reproduce with a test: a Uint32SliceDelete that empties a slice must delete the key and return.
      Today it hangs forever: `gateway.go` ~1963 calls `swampObj.DeleteTreasure` while the handler still
      holds the treasure guard taken at ~1942; `deleteHandler` (swamp.go ~2937) waits for the same guard.
      The hang holds safeops `LockSystem` and the vigil and blocks the chronicler writer, so the swamp
      cannot flush and graceful shutdown can hang. The test needs a timeout so a regression fails, not hangs.
- [x] 1.2 Fix: delete under the guard already held (e.g. a guarded delete in the swamp package such as
      `DeleteTreasureGuarded(key, guardID)`, or reuse the internal delete path without re-acquiring).
      Do NOT release the guard and then delete: a concurrent push could land in between and be deleted.
- [x] 1.3 Concurrency test: a push racing the emptying delete never loses the pushed value.
- [x] 1.4 Grep the gateway and swamp packages for any other "call a guard-taking swamp method while
      holding the guard" pattern; fix or list.

## Phase 2: small error-handling and doc fixes

- [x] 2.1 `hydra.IsExistSwamp` (hydra.go ~576): an `os.Stat` error on `.hyd` other than not-exist must be
      returned as an error (today it falls through to the V1 folder check). Test with an unreadable path
      if feasible, otherwise a filesystem seam.
- [x] 2.2 `Uint32SliceIsValueExist` (gateway.go ~2061): do not ignore the `Uint32SliceGetAll` error
      (a key with other content must not read as "value not present"); return the proper error code. Test.
- [x] 2.3 `Count` (gateway.go ~1455): the `codes.NotFound` check is dead (`checkSwampName` never returns it).
      Remove it or replace it with a comment stating the real contract. Do NOT change behaviour
      (missing swamp → FailedPrecondition → SDK `ErrCodeSwampNotFound`).
- [x] 2.4 `app/server/server/server.go`: the `Stop()` doc comment and the interceptor allowlist comment say
      "reads keep flowing during the drain". In practice every swamp read gets `Unavailable` once the
      flag is set. Make the comments true.
- [x] 2.5 Ask Péter (4-part question format) whether reads SHOULD keep flowing during the drain
      (serve open swamps until hydra.GracefulStop starts). Not part of this release unless he says so.

## Phase 1b: safe destroy of emptied swamps (Péter, 2026-12-03: no empty swamp may be left behind)

Why: every auto-destroy path (`DeleteTreasure`, the shift paths, `CloneAndDeleteTreasuresByKeys`,
`CloneAndDeleteExpiredTreasures`) calls `Destroy()` when the count hits 0. `Destroy` sets closing, waits
for the active vigils, then deletes the files without re-checking the count: a writer that got the swamp
before closing=1 saves into it, gets success, and its value is deleted with the files.
Phase 1 left emptied swamps behind in `Uint32SliceDelete` to avoid this race; Péter wants no garbage left.

- [x] 1b.1 Test that reproduces the race on the current code (write lands during Destroy's vigil drain,
      value lost after reload). Must fail now, pass after the fix; no flakiness.
- [x] 1b.2 `DestroyIfEmpty`: like `Destroy`, but after the vigil drain and under `s.mu` re-check the count;
      0 → destroy, otherwise a normal close with flush (no data loss). Use it in every auto-destroy path.
- [x] 1b.3 `Uint32SliceDelete`: after the loop, with no guard held, destroy the swamp through
      `DestroyIfEmpty` when it became empty (zero write interval and non-zero alike). Test: emptied swamp is
      gone (`IsExistSwamp` false, no `.hyd` left) and a racing push is never lost.
- [x] 1b.5 Zero write interval: a racing Uint32SlicePush and Uint32SliceDelete can lose an update after reload
      (seen without any destroy). Find the cause, check on `main` whether it is pre-existing or from this branch,
      fix with a test that fails on the old code.
      Cause (pre-existing, same on `main`): with a zero write interval `SaveFunction` releases the caller's guard
      before writing, and the handler's deferred release runs a second time. Guard IDs restarted at 1 whenever the
      queue emptied, so the next holder got the same ID and the late release dropped its guard; the file writer then
      failed `CanExecute` ("cannot encode treasure") and skipped a treasure it had already taken from the buffer.
      Fix: guard IDs are never reset (`guard.go`). Tests: `guard.TestStaleReleaseKeepsNextHolder`,
      `swamp.TestZeroWriteInterval_CallerReleaseAfterSaveKeepsNextHolder` (both fail on `main` and the old branch
      code), the gateway racing test now runs for every write interval.
- [x] 1b.6 Gateway `Delete` with several keys: if a mid-loop `DestroyIfEmpty` ends in a close (a racing write
      kept the swamp alive), later keys must not be reported deleted while they stay on disk.
      Fix: every key is deleted under its guard with `DeleteTreasureGuarded` (no auto-destroy), and the emptied swamp
      is destroyed once after the loop through `DestroyIfEmpty`, as in `Uint32SliceDelete`.
      Test `TestGateway_Delete_KeyReportedDeletedIsGoneAfterRacingWrite` (deterministic, fails on the old handler).
- [x] 1b.7 Vigil lost wakeup: `CeaseVigil` broadcasts without `v.mu`, so a `WaitForActiveVigilsClosed` between its
      count check and `Wait` can hang forever (Destroy/DestroyIfEmpty/Close depend on it). Fix with a test.
      Fix: the release that brings the count to 0 broadcasts under `v.mu` (a leaf lock); the others stay lock-free.
      Test `vigil.TestCeaseBetweenCheckAndWaitWakesTheWaiter` puts the cease into the window through a test hook
      (deterministic; hangs on the old code).
- [x] 1b.8 `Close`/idle eviction vs a stale explicit `Destroy` can still double-teardown (second closed event,
      files deleted under the next instance). Extend the `closedNotEmpty` protection to every close path. Test.
      Fix: `closedNotEmpty` became `closeOwnsTeardown`, set by `markClosing` (Close, idle eviction, DestroyIfEmpty).
      A `Destroy` that finds it waits for the teardown and returns whether it destroyed the swamp; the gateway
      retry destroys the fresh instance. Test `TestDestroy_StaleInstanceClosedByCloseIsNotTornDownAgain` (Close and
      idle eviction).
- [x] 1b.9 No garbage: when `DestroyIfEmpty` loses the teardown to idle eviction or GracefulStop `Close`, an emptied
      swamp is closed, not destroyed, and its file stays. An emptied swamp must never stay on disk. Test.
      Fix: every close path (`finishClose`) first checks whether a delete emptied this instance; if so it waits for
      the vigils, re-checks the count under `s.mu` and destroys the swamp when still empty (else flushes).
      `DestroyIfEmpty` is now `markClosing` + `finishClose`. Tests `TestClose_RemovesOnlyAnEmptiedSwamp`,
      `TestIdleClose_EmptiedSwampLeavesNoFile`, `TestClose_EmptiedSwampKeepsWriteThatLandsDuringClose`,
      `hydra.TestIdleClose_EmptiedSwampIsGone`.
- [x] 1b.4a Independent review round 1 of phase 1b (fixed capMu deadlock and stale Destroy, 467b7f3).
- [x] 1b.4 Independent review of the phase 1b diff; full phase 3.1 test round again.

## Open for a later release (found in review, pre-existing, not data loss caused by this branch)

- (soak, 2026-12-04, pre-existing) A write that waits for the guard of a treasure that a delete or shift removes
  meanwhile saves the stale, deleted treasure: `IncrementXxx` resolves the treasure before the guard, finds its
  content cleared (Void) and starts from 0; if another call re-created the key in between, `SaveFunction` takes
  the existing-key branch with an object that is no longer the key's live treasure. The increment is
  acknowledged and lost in memory, and its batch writes a delete marker for the key. Seen once in the -race soak
  (seed 7: `+1 -> 1`, `-4 -> -4`, shift then observed 1); a deterministic swamp-level repro (hold the guard,
  delete, re-create, release) shows the same result. Fix direction: after taking the guard, re-check that the
  treasure is still the key's live one and retry on the live one (as `deleteKeyKeepSwamp` does), in the
  increment, patch, Set and slice paths.

- `chroniclerV2.Load` only logs a failure and returns an empty swamp; a later write + delete then destroys the
  unreadable file (same on `main` via DeleteTreasure auto-destroy). Needs Load to report errors.
- Empty `.hyd` files left by older versions are not cleaned up (needs a "loaded cleanly with 0 entries" signal).
- `Close` of a swamp that no delete emptied does not wait for vigils; a writer holding a vigil across that
  flush can lose its write (GracefulStop relies on gRPC draining first). Fixed in 6.2.
- Vigil count can go negative (auto-destroy paths release twice): fixed in 6.3. Still open: `SaveFunction`
  releases the caller's guard on zero write interval swamps.
- SDK: `Uint32SliceIsValueExist` maps a missing key (InvalidArgument) to `ErrCodeUnknown`.

## Phase 3: verification

- [x] 3.1 Tests of the touched packages: `./app/server/gateway/... ./app/core/hydra/... ./sdk/go/hydraidego/...`,
      always core-limited: run the Trendizz wrapper `~/development/trendizz-monorepo/cmd/go-local.sh test -count=1 <pkgs>`
      from this repo root (it shares the machine-wide lock). Check `uptime` first, wait above load 20.
      Plus `go vet` (through the same wrapper) and `gofmt -l` on touched files.
- [x] 3.2 Independent review by a separate agent on the whole branch diff vs `main`; it fixes what it finds.
- [x] 3.3 A short `docs/bugs/` entry or release-note paragraph for users: affected versions
      (server v3.12.0 to v3.19.10), upgrading the server is enough, SDK unchanged.

## Phase 4: merge + release (Péter's yes per step)

- [x] 4.1 Ask Péter: merge the branch into `main` and push `main` to `origin`.
- [x] 4.2 Ask Péter: cut **server v3.19.11** (patch) with the `hydraide-release` skill (tag `server/v3.19.11`,
      CI `cd_server.yaml`, release note in his voice). hydraidectl and SDK: no release.

## Phase 5: live upgrade on hydra (Péter's yes, quiet time)

- [ ] 5.1 Load the Trendizz `trendizz-hydraide-ops` skill (in ~/development/trendizz-monorepo): client
      dependency map, backup first, upgrade order. Ask Péter for the time window (the live API workers send mail).
- [ ] 5.2 Upgrade the fleet to v3.19.11, verify every instance and every client reconnects, watch the logs
      for 15 minutes (Graylog / journalctl).
- [ ] 5.3 Update the Trendizz ops skill's version note and the memory entry
      `~/.claude/projects/-home-bearbite-development-trendizz-monorepo/memory/project_hydraide_shutdown_read_bug.md`.

## Phase 6: follow-up hardening (Péter, 2026-12-04: fix the follow-ups except old empty files, test to exhaustion)

Branch `fix/load-close-vigil-hardening`. Server v3.19.12 + Go SDK patch release, each on Péter's yes.

- [x] 6.1 `Load` failure must never look like an empty swamp: a `.hyd` that cannot be read (open error, corrupt
      index, partial load) makes the summon fail with an error (gateway `Internal`), the file stays untouched,
      and no close/destroy path can delete it. Tests: unreadable file, corrupt file, truncated file.
      Done in 287e7de: `Chronicler.Load` returns `ErrSwampLoadFailed`, hydra uses `swamp.Open` and does not store
      the swamp, a chronicler whose load failed never writes, compacts or deletes the file.
- [x] 6.2 Every close path (`Close`, idle eviction, hydra GracefulStop) waits for active vigils before the flush,
      not only for emptied swamps, without a new deadlock or an unbounded shutdown. Test: a write holding a vigil
      across a close is not lost.
      Done: `finishClose` starts with `drainVigilsForClose` for every close path (no limit, loud log after 10 s);
      GracefulStop closes through `CloseWithVigilDeadline` (start + 30 s, also reaches a close that already runs),
      after which the swamp is flushed anyway with a loud log. Tests `TestClose_KeepsWriteOfVigilHolder`,
      `hydra.TestGracefulStop_KeepsWriteOfVigilHolder`, `TestCloseWithVigilDeadline_*`; idle eviction see 6.3.
- [x] 6.3 Vigil accounting: no double `CeaseVigil` (auto-destroy paths release inside the swamp and again in the
      handler), count can never go negative; a negative count could hide a live writer from a destroy. Test.
      Done: the swamp never releases the caller's vigil and never destroys itself inside `DeleteTreasure` /
      `CloneAndDelete*`; the gateway shift handlers release their (now idempotent) vigil and call `DestroyIfEmpty`
      (`destroyEmptiedAfterRelease`), as `Delete` and `Uint32SliceDelete` already did. `CeaseVigil` never goes
      below zero (logs the first underflow with a stack). Tests `vigil.TestExtraCeaseDoesNotHideNextVigil`,
      `TestIdleClose_ExtraReleaseDoesNotHideLiveWriter`, `gateway.TestGateway_EveryPathReleasesItsVigilOnce`.
- [x] 6.4 Go SDK: `Uint32SliceIsValueExist` maps `InvalidArgument` (missing key) like `Uint32SliceSize` does;
      audit every SDK call's status-code switch for the same gaps (Unavailable/Internal/FailedPrecondition/
      InvalidArgument) and fix them. Tests.
- [x] 6.7 (review of 6.1, F1) V1 `Load` treated every `fs.ErrNotExist` as "missing folder = empty swamp", but
      `GetAllFileContents` wraps a per-file open error the same way: a dangling symlink or a chunk removed
      between `ReadDir` and `Open` loaded the swamp empty and a destroy deleted every chunk. Only a missing
      folder now returns the new `filesystem.ErrFolderNotExist`; any per-file error is fatal. Tests
      `TestLoadFailure_V1_DanglingChunkLink` (fails on the old code), `TestLoad_V1_MissingFolderIsEmpty` (guard).
- [x] 6.8 (F2) Go SDK `ProfileSaveBatch`: the server `Delete` fails the whole RPC on the first swamp it cannot
      open (after deleting the earlier swamps' keys), and the SDK then returned a top-level error and skipped
      the Set of every swamp on every server. A failed grouped delete is now retried swamp by swamp; only the
      swamps whose delete still fails get the error through the iterator and skip their Set. `ProfileSave`
      (single swamp) already returns the delete error and skips the Set. Tests
      `TestProfileSaveBatch_OneBadSwampDoesNotBlockTheOthers` (one server and one server per swamp, fails on
      the old code), `TestProfileSaveBatch_DeleteStepMissingSwampStillSaves` (guard);
      `TestProfileSaveBatch_DeleteStepInternalIsAnError` adapted (the error now arrives through the iterator).
- [x] 6.9 (F3) V2 crash leftovers that were refused forever now load as an empty swamp: (i) a block header that
      reached the disk with its body zero-filled (power loss, XFS/ext4 writeback), only when every byte after
      the header is zero; (ii) a fresh V3 file cut inside its swamp name (`v2.IsCutSwampNameLeftover`), which
      `ensureWriter` removes and recreates instead of appending after the cut name. Tests
      `TestLoadFailure_V2_ZeroBodyBlock`, `TestLoadFailure_V2_CutSwampNameOfNewFile` (recoverable cases fail on
      the old code; partly zero body and another swamp's name stay fatal).
- [x] 6.10 (F5) A complete block that fails its checksum (bit rot) is fatal also when live entries remain;
      `repairDamagedFileLocked` runs only when every skipped region and the tail are torn writes
      (`v2.IsTornWrite`, one rule set for 6.9 and the old tail rules). Operator-only `v2.SalvageFile(path,
      maxBlockSize)`: backup next to the file, rewrite from the valid blocks, report of the dropped regions
      (declared entry count, keys and operations when the block still decodes); not wired anywhere. Tests
      `TestLoadFailure_V2_BitRotWithLiveEntries` (first, middle, last block fail on the old code; a zero region
      in the middle stays recoverable), `TestSalvageFile_*`. No existing test asserted a silent repair of bit
      rot: the `TestRecovery_*` files use orphan headers and cut blocks, which stay torn writes.
- [x] 6.11 (side finding of 6.10) A rewrite from the skipping block walk never drops damage of stored data:
      `Compactor.Compact` (also `ForceCompact`, `CompactIfNeeded`, `CompactDirectory`, hydraidectl `compact`,
      the chronicler's inline/Close compaction and `ForceCompaction`, gateway `CompactSwamp`) and the
      hydraidectl V2 format migration check every skipped region with `v2.IsTornWrite` (shared
      `FileReader.NonTornDamage`, also used by `Load` now). A non-torn region aborts before any temp file is
      written, logs `slog.Error` with path, swamp and region, and returns `v2.ErrNonTornDamage` (`*v2.DamageError`).
      `ShouldCompact` (compact dry-run) reports it too. Callers: the chronicler logs it, stops inline
      compaction for that session (`damageFound`) and keeps writing; Close finishes with every write on disk;
      `ForceCompaction`/`CompactSwamp` return the error (`Internal`); the CLI commands list the file as failed
      and go on. `CompactFromIndex` callers (Load self-heal, torn-write repair, `SalvageFile`) already work from
      a checked index. Tests `v2.TestCompact_RefusesBitRot` (Compact, ForceCompact, CompactIfNeeded),
      `v2.TestCompactDirectory_DamagedFileReportedOthersCompacted`, `TestForceCompaction_RefusesBitRot`,
      `TestInlineCompaction_RefusesBitRotKeepsWrites`, `cmd.TestMigrateFileV2Format_RefusesBitRot`,
      `cmd.TestCompactSwamp_RefusesBitRot` (all fail on the old code); torn-tail guards
      `v2.TestCompact_TornTailStillCompacts`, `cmd.TestMigrateFileV2Format_TornTailStillMigrates`.
- [x] 6.17 (soak F5) Zero write interval swamp + explicit `Close` racing `Set`/`Delete` lost acknowledged writes.
      Cause (pre-existing, same on `main`, at least since `server/v2.1.1`): concurrent flushes of one swamp
      were never serialised. The "already writing" check in `fileWriterHandler` returned only from its inner
      closure, so every zero-interval `Save` ran its own flush next to the others. A flush that took a delete
      marker from the write buffer and was slow to reach the chronicler (flush slot, chronicler lock) wrote it
      AFTER a later flush wrote the re-created key's value: the file replayed insert, delete. Memory was right,
      so only the reload after a close showed it. Fix: `flushMu` serialises every flush from `TakeAll` through
      `Write` + `Sync` (waits instead of skipping, so a zero-interval `Save` still returns with its value on
      disk); `finishClose` holds it from its last flush through the chronicler close. Lock order flushMu,
      flush slot, chronicler lock, treasure guards; no caller holds a guard or `s.mu` when it flushes. Test
      `swamp.TestZeroWriteInterval_ConcurrentFlushesKeepBatchOrder` (hook between `TakeAll` and `Write`,
      deterministic, fails on the old code); the soak repro `TestGateway_Stress_ZeroIntervalSetDeleteWithCloseKeepsWrites`
      passes (seed 61, failed in 4-6 s before). The allow-listed "file pointer callback failed" line is benign
      (chronicler v2 sets the file name under the guard before the callback) and stays allow-listed.
- [x] 6.18 (soak F6) A buffered swamp's writer found its folder gone ("cannot initialize swamp file writer ... no
      such file or directory"), the flush was dropped, keys went missing or came back.
      Cause (pre-existing, same on `main`, at least since `server/v2.1.1`): `SummonSwamp`'s per-name gate (a
      `sync.Cond` in `summoningSwamps`) deleted itself from the map when its waiter count hit 0, but only
      summoners that waited raised the count and every summoner lowered it. With one summoner inside and exactly
      one waiting, the first one's exit removed the gate while the second went in; a third created a new gate
      and ran next to it. When the swamp had just closed, both created and handed out an instance: two live
      instances of one swamp. Writes into the replaced one were acknowledged and never seen again; its
      auto-destroy (an emptying `Uint32SliceDelete`/`Delete`) removed the file and the hash folders under the
      other one, whose lazily opened writer then failed with ENOENT; its closed event dropped the other one
      from the map. Evidence: temporary instrumentation (a `Swap` at the map store logging a replaced live
      instance) fired in 5 of 15 smoke runs on the old gate (phase 2, right after a racing restart, swamp
      `stress-buf/realm/sw-0`); both ENOENT failures of those runs were on that swamp's file right after it.
      Fix: `enterSummon` (a refcounted per-name gate with a one-token channel under `summonGatesMu`; the last
      user removes it; a summoner waiting for it still honours ctx). Hardening: `ensureWriter` creates the
      file's folder before it creates a new file, and the "cannot initialize swamp file writer" error names
      the swamp and the number of treasures that are not on disk. The folder step also covers a second way to
      lose the folder: hash folders are shared, and another swamp's destroy (`cleanupEmptyFolders`) can remove
      a shared folder that is empty between a summon and its first, lazy write. A failed flush is not retried:
      the transient cause (a folder removed under a live writer) is gone at the root and self-heals now; what
      remains (permission, disk full, I/O error) is persistent, would fail every retry too, and is logged as an
      error with the swamp and the lost count. Tests `hydra.TestSummonSwamp_OneSummonPerNameEvenAfterAWaiterLeft`
      (hook inside the gate, deterministic, fails on the old code), `chronicler.TestV2Write_RecreatesAMissingFolder`
      (fails on the old code); `TestPhantomEmptyBeaconRace` now closes its swamps (their tickers recreated the
      folder during the TempDir cleanup). Smoke 15/15 clean on the fixed gate with the instrumentation still in and the
      folder hardening left out (old gate: 5/15 failed).
      Soak after 6.17 + 6.18 (`HYDRAIDE_STRESS_ZERO_CLOSE=1`, 10 min each): seeds 61 and 44 clean; seed 7 with
      -race failed on two pre-existing problems: a data race in `MarkShuttingDown` (it replaced the subscriber
      `sync.Map`s under concurrent readers; fixed, `TestMarkShuttingDown_ClearsSubscribersWhileTheyAreRead`
      fails under -race on the old code) and one lost increment (see "Open for a later release"); seed 7 and
      seed 9 with -race clean after the race fix. Smoke 30/30 clean.
- [x] 6.19 (pre-existing, since `2.0.7`) The value index went out of order after writes. Causes: (i)
      `addToValueBeacon` re-sorted with the int64 comparator whatever the index type was; on any other type
      `SortByValueInt64*` fails before it reorders, so a key inserted after the build stayed at the end in arrival
      order (int64 was right); (ii) a value change of an existing key (same content type: `Set`, every
      `Increment*`, patches) was never re-sorted in any index; the beacon holds the object, so the key kept its old
      position, int64 included; the same held for a changed `ModifiedAt` / `CreatedAt` in the update-time /
      creation-time index (a key whose `ModifiedAt` was 0 at insert never entered it); (iii) all value types share
      one beacon pair, and a read with a second value type got the first type's order; (iv) `GetBeacon` knew only
      int64/float64/string, so `CloneAndDeleteMatchingTreasures` (gateway ShiftMatching, since `v3.17.0`) by a
      uint8..int32 or float32 index failed with "beacon not available". Fix: one type -> comparator mapping
      `sortBeaconBy` used by `buildBeacon` and `addToValueBeacon`; the pair records its value type
      (`valueBeaconType`), a read with another value type re-sorts it under `beaconBuildMu`; `SaveFunction`'s
      modify branch re-files the treasure (delete + add + sort, `refileChangedSortKeys`, under `beaconBuildMu`)
      in the value / update-time / creation-time index whose key changed; `GetBeacon` covers every value type.
      Checked, no comparator mismatch: key, creation/update/expiration-time incremental paths, `PatchExpired`,
      delete (order-preserving removal). A typed zero (6.16) sorts as 0 in both paths. Tests
      `TestValueBeacon_{IncrementalMaintenanceKeepsTypeOrder,ZeroValueSortsLikeABuild,ReadWithAnotherValueTypeResorts,
      ShiftMatchingByEveryValueType}` (every value type, each compared with a fresh build),
      `TestTimeBeacons_ModifiedTimesAreRefiled`; all fail on the old code except the int64 cases of the zero and
      shift tests (regression guards).
- [x] 6.20 (6.19 side finding, pre-existing, since `2.0.7`) A value index over treasures whose content is not the
      index type (void, e.g. a zero lost by a record written before 6.16, or another type) had no order: the
      int64 sort refused the whole index, so `buildBeacon` never published it, every read pushed all treasures
      again (`PushManyFromMap` appends: the ordered slice grew by the swamp size per read, a memory leak) and
      returned them unsorted; the other comparators returned false both ways for such a treasure, not a strict
      weak ordering, so the whole order could break. Fix: one generic comparator `beacon.sortByValue` behind
      all 22 `SortByValue*` methods. Rule: a treasure whose content is not of the index type is smaller than
      every value of the type (first ascending, last descending, so DESC is ASC reversed); values are read once
      per sort, `cmp.Less` (a float NaN sorts first, also a strict weak ordering), stable sort. The value sort
      can no longer fail; `buildBeacon` also resets an unpublished beacon before it pushes (a retried build
      can never double-push). Why "smallest": the non-matching treasures that exist in production are lost
      zeros, and the SDK reads a void value as the zero value of the model field, so for unsigned and string
      indexes the key sits where the client's own value (0, "") sits; DESC reads (top N) get real values
      first; the filters and the matching shift evaluate each treasure with its predicate, so the position
      only changes which keys a page shows, never what a filter matches. Test
      `TestValueBeacon_NonMatchingValuesHaveOneOrder` (every value type, void + other type, ASC/DESC, three
      reads with the ordered length asserted, inserts and type changes after the build, compared with a fresh
      build); fails on the old code for every type (int64: `read 0 desc: ordered beacon holds 14 rows, want 7`).
- [x] 6.21 (6.19 side finding, pre-existing, since `2.0.7`) `SetContentVoid` on a treasure that held a value
      only marked the content changed; the value stayed in memory and was written back to disk. Callers:
      only the gateway `keyValuesToTreasure` (nil pair, `VoidVal`, and the default branch of a pair without
      any value). The SDK sends `VoidVal=true` alone for an empty `omitempty` value field of a catalog model
      (`convertCatalogModelToKeyValuePair`), and `VoidVal=true` plus the typed zero (e.g. `StringVal=&""`)
      without `omitempty`; the gateway checks the typed fields first, so the second form keeps the typed zero
      (6.16). Profiles skip empty `omitempty` fields (no write); patches never write void. Semantics: a void
      write replaces the whole content like every other `SetContent*` (`Content{Void: true}`); the type change
      flag stays unset as for the other setters, so `SaveFunction` takes the content-changed re-file and the
      value index files the key with the non-matching ones (6.20). Tests
      `TestGateway_VoidWriteClearsTheHeldValue` (in memory and after reload, both write intervals, plus the
      typed-zero form) and `TestValueBeacon_VoidWriteIsRefiled`; both fail on the old code.
- [x] 6.22 (6.19 side finding, pre-existing since `v3.13.0`) `SaveFunction`'s `ExpirationTime` re-file ran
      outside `beaconBuildMu`. Between the ASC and DESC halves of a build its `Add` into the unbuilt DESC half
      marked it initialized with one row; the build skipped it and every descending read by expiration time
      returned that one treasure. Fix: `refileExpirationTime` under `beaconBuildMu`. Same class, also fixed:
      `deleteTreasureFromBeacons` (every delete) skipped the unbuilt DESC half, whose build then filed the
      deleted key from its earlier snapshot (stale row in the index). Lock order: every holder of
      `beaconBuildMu` (`buildBeacon`, `addTreasureToBeacons`, `refileChangedSortKeys`, now these two) only
      waits for the per-beacon mutexes, `beaconKey`'s mutex and treasure read locks, which no caller holds
      across these calls; none of them calls another holder (the content type branch calls delete and add one
      after the other). Deterministic tests `TestExpirationBeacon_RefileWaitsForABuild` and
      `TestBeacons_DeleteWaitsForABuild` (the test replays the build under the lock and runs the write between
      the halves); old code: `desc: got [b], want [b d c a]` and `desc: got [a d b c], want [a d b]`.
- [x] 6.23 (review of 6.19) Every save of a once-changed treasure re-sorted the built indexes whole. A treasure's
      change flags (`contentChanged`, `modifiedAtChanged`, `createdAtChanged`) are never reset, so
      `refileChangedSortKeys` ran on every later save of it, also one that kept the sort key (e.g. only
      `ModifiedAt` or the expiration moved), and did delete + add + a full `sortByValue` (n items, `SliceStable`)
      under `beaconBuildMu`; on `main` such a save paid no sort. Fix: `beacon.InOrder` finds the entry (binary
      search for its tie range, pointer match) and checks it against its two neighbours with the index's
      comparator (`beacon.Compare*`, `indexCompares`, the `sortByValue` rules: non-matching smallest,
      `cmp.Compare`): still in order, nothing happens (O(log n) comparisons, no allocation, no lock beyond the
      beacon read lock); out of order, missing or held as another object, that half is sorted whole as before.
      Inserts keep a full sort, as on `main`, but append and sort now run as one locked step
      (`beacon.AddAndSort`): before, a concurrent reader could get the new entry appended at the end, out of order
      (pre-existing, found by the 6.27 reader test). A cheap remove + binary-searched insert was built first and
      dropped: callers change the live object the index holds before `Save`, so another writer's entry can hold
      a new, not yet re-filed key while a re-file or insert runs; a binary search over such a slice can put an
      entry in the wrong place for good (e.g. `[1, 2, U, 4]` with U changed from 3 to 0: inserting 1.5 probes U,
      goes right and files `[1, 2, U, 1.5, 4]`), while a full sort orders every entry by its current key and
      repairs such leftovers. Tests
      `TestIndexRefile_UnchangedSortKeySaveDoesNotReorder` (test hook `indexReorderTestHook` counts full sorts),
      `TestIndexes_RandomWritesMatchASort` (random inserts, value/time changes with many ties and deletes against
      the value, creation- and update-time indexes, compared by sort key),
      `TestValueIndexes_ConcurrentUpdatesLeaveIndexesSorted` (concurrent in-place updates, then every index in
      order), `BenchmarkSaveUnchangedSortKey` (50k entries: 35.6 ms/op old, 3.3 µs/op new). The first and the
      6.27 tests fail on the old code; the random and concurrent-update tests are guards (they pass on it).
- [x] 6.24 (review of 6.12) A panic in a swamp creation (recovered by the gateway's `handlePanic`) skipped
      `endSwampCreation`, so `creations` stayed at +1 and every later GracefulStop waited for it until the 100 s
      budget. Fix: the creation and the `Store` run in a closure that defers `endSwampCreation` (it still runs
      after the `Store`). Test `hydra.TestSummonRacingGracefulStop_PanickingCreationEnds` (panicking
      `duringSwampCreation` hook).
- [x] 6.25 (review of 6.12) GracefulStop's second closer read the in-flight creation count only when it ran: a
      creation that stored its swamp after the first pass's snapshot and ended before that read was missed by
      both passes and left to the 10 s force pass (with its Error log). Fix: the count is taken synchronously
      after the flag is set and before the first pass starts; a counted creation is closed by the pass after
      `creations.Wait`, an uncounted one had stored its swamp before the first pass. Also the force pass no longer
      does `closersWG.Add(1)` (it could follow the count reaching zero: a WaitGroup reused while its Wait may not
      have returned, and `closersDone`, already closed, let GracefulStop return during the force flushes); it has
      its own done channel that the loop also waits for. Test
      `hydra.TestSummonRacingGracefulStop_CreationEndingBeforeSecondPassIsClosed` (hooks `afterFirstClosePass` /
      `beforeCreationsClosePass`, nil in production).
- [x] 6.26 (review of 6.14) `Set` and `Uint32SlicePush` answered `ErrLiveTreasureKeepsChanging` with
      `codes.Aborted`, which the Go SDK maps to `ErrorShuttingDown`. Now `codes.ResourceExhausted` (server-only
      change): the SDK client's retry policy retries it with backoff. The claim that the request is safe to
      repeat was wrong once another key of it was saved; corrected in 6.28 (`ResourceExhausted` only while
      nothing was written, `OutOfRange` after). The message names the key and what the request already wrote
      (`Set`: the keys and swamps before it). Test `TestGateway_LiveTreasureKeepsChanging_IsNotAShutdown`
      (the guard helper replaced through the package variable `guardLiveTreasure`).
- [x] 6.27 (review of 6.19) All value types shared one index pair (`valueBeaconASC/DESC` + `valueBeaconType`):
      `findInValueBeacon` and `GetBeacon` callers (the matching shift) read the pair after `buildBeacon`
      returned, outside `beaconBuildMu`, so a concurrent read with another value type could re-sort it under them,
      and inserts were sorted by the type read last. Fix: one lazily created pair per value type
      (`valueIndexes`, an `atomic.Pointer` per type; a type nobody reads by costs nothing), each built and kept
      up only once read; the type switch is gone. Tests `TestValueIndexes_EachTypeKeepsItsOrder` (an int64 index
      held across a string read keeps its order, writes interleaved with reads of both types) and
      `TestValueIndexes_ConcurrentReadersOfTwoTypes` (-race).
- [x] 6.28 (review of 6.26) `ResourceExhausted` for every `ErrLiveTreasureKeepsChanging` let the SDK client
      (`client.go` RetryableStatusCodes: UNAVAILABLE, DEADLINE_EXCEEDED, RESOURCE_EXHAUSTED, INTERNAL, UNKNOWN)
      replay a request whose earlier keys were already saved: `CatalogCreateMany`/`CatalogCreateManyToMany`
      reported their own new keys as `ErrCodeAlreadyExists`, `CatalogSaveMany` read NEW as NOTHING_CHANGED, a
      newer write of another client to a saved key was overwritten with the older value, and a push put back
      values that a racing `Uint32SliceDelete` removed. Fix (server only, no proto or SDK change): `Set` and
      `Uint32SlicePush` track whether any key of the request reached `Save` (`savedAny` across all swamps of a
      `Set`; `pushedAny` over every key of a push, which goes on after a failing key). Nothing saved:
      `ResourceExhausted` (retried, a replay equals a later resend). Something saved: `codes.OutOfRange`, which
      the client does not retry and the SDK has no meaning for (`ErrCodeUnknown` with the message, which names
      the key, what was saved and that the whole request must not be repeated). `Internal` (suggested) is in
      the retry list too; `FailedPrecondition` is "swamp not found" for `Uint32SlicePush` (`errorHandler`).
      Tests `TestGateway_LiveTreasureKeepsChanging_IsNotAShutdown` (first-key failure retryable, later-key
      failure not, for both calls) and `TestGateway_LiveTreasureKeepsChanging_NoReplayAfterAWrite` (the
      gateway served over bufconn to a client with the SDK retry codes: the saved key goes through the guard
      once, a request that wrote nothing is replayed). Old code: `does not contain "nothing in this request was written"` and the replay test `Set: max retries exhausted: failed after 5 attempts: ... ResourceExhausted` (grpc-go caps the attempts at 5, so key `a` was saved 5 times).
- [x] 6.29 (review of 6.23) `beacon.AddAndSort` sorted with a comparator that read the live treasures, two
      treasure read locks per comparison, while a writer may change an entry's content in place under only
      its treasure guard: a value that changes between comparisons makes the comparator inconsistent and the
      sort can misplace entries that did not change (`sortByValue` already read each value once). Fix:
      `AddAndSort` takes a `beacon.SortFunc`; `beacon.SnapshotSort` (key and time types) and
      `beacon.SnapshotSortValue` (value types, the 6.20 rules: non-matching smallest, `cmp.Compare` NaN first)
      read each sort key once and sort that snapshot, stable. `sortByValue` now uses `SnapshotSortValue` (one
      implementation). `indexCompares` became `indexOrders` (comparator + snapshot sort per type and order).
      The `refileInIndex` fallback (out-of-order entry) sorted through `sortBeaconBy`, whose key and time sorts
      are `sort.Slice` with live reads (pre-existing methods); it now sorts with the snapshot sort
      (`beacon.SortWith`). `sortBeaconBy` stays for `buildBeacon` only. Test
      `TestInsertIntoIndex_ReadsEachSortKeyOnce` (an insert into a built 200-entry int64 pair reads each value
      once per half, counted through a wrapping treasure, and both halves are in order). A deterministic test of
      the misplacement itself needs a value changing between two comparisons inside the sort, which depends on
      the sort algorithm's comparison sequence; the read count proves the snapshot instead. Old code: `the insert read the sort values 1028 times, want 402`.
- [x] 6.30 (review, pre-existing) The `ResetContent*` setters set `contentTypeChanged`, which nothing cleared, so
      every later save of such a treasure took the content-type branch of `SaveFunction`: delete from every
      index and `addTreasureToBeacons` (a full sort of each built index), and `SetContent` kept forcing
      `contentChanged`. Production callers: none (no gateway, patch or SDK path calls a `ResetContent*`; only
      the treasure tests and direct Go users of the treasure API), so this was latent. Fix: new
      `Treasure.ClearContentTypeChanged(guardID)`, called by `SaveFunction` under the caller's guard right after
      the content-type re-file (before the zero-interval path releases the guard) and after the first-save
      `addTreasureToBeacons`. Readers of the flag checked: only `SaveFunction` and `SetContent` (no chronicler or
      beacon reader). Test `TestIndexRefile_ContentTypeChangeRefilesOnce` (int64 -> string on one key of a built
      int64 pair: the change re-files, the next 5 saves sort nothing, the string key sits first ascending and
      last descending). Old code: `saves after the type change was filed re-sorted the indexes 10 times, want 0`.
      Scope (third review): the change only affects direct users of the treasure API, since nothing under `app/`
      outside the treasure package calls a `ResetContent*`. The void branch of the re-file (a type change to
      void: deleted from every index, not added back) is unreachable from the gateway; a void treasure moved
      by it is in no sorted index (only in the swamp's key map), while a fresh build (or the next load) files the same treasure in the key index,
      the time indexes of its non-zero times and every value index as a non-matching entry (pre-existing, not
      changed).
- [x] 6.31 (review of 6.27, doc only) A per-type value index pair, once built, lives until the swamp closes:
      up to 11 pairs per swamp, each holding every treasure twice, and every insert sorts each built pair.
      Documented at `valueIndex` and in Deviations; no code change.
- [x] 6.32 (review of 6.28) `Set` set `savedAny` only for a failing key's own answer: once an earlier swamp of the
      request had saved a key, a later swamp's failure kept its own code, which the SDK client retries
      (`summonSwampForWrite` "kept closing" and a shutdown are `Unavailable`, an `IsExistSwamp` error is
      `Internal`), so grpc-go replayed the request and wrote the saved swamps' keys again. The same held for
      the multi-swamp `Delete` (a later swamp's `checkSwampName` hydra error or summon failure after earlier
      keys were deleted: the replay reports them `NOT_FOUND` and deletes a key another client re-created in
      between). Fix: in `Set` every failure after `savedAny` (a swamp-level one through the new
      `appliedThenFailedStatus`, a key one through `liveTreasureKeepsChangingStatus` as before) is
      `codes.OutOfRange`; the message names the failing swamp, keeps the original code and message and says
      what was applied and that the request must not be repeated. `Delete` tracks `deletedAnySwamp` the same
      way. Also (review T3): `savedAny` is set only when `Save` changed the key (`!= StatusSame`), and
      `pushedAny` only for a push without error whose `Save` changed the slice, so a request that wrote nothing
      stays retryable. Note: a treasure's change flags stay set after a save, so `StatusSame` comes only from a
      treasure loaded from disk and not changed since (a `Set` with a value always reports a change, the
      setters set the flag unconditionally; pre-existing). Test hook: package variable `summonForWrite`
      (used by `Set` and `Delete`). Handlers checked: `Set` (fixed), `Delete` (fixed), `Uint32SlicePush`
      (single swamp, summon before any key; T3 only), `Uint32SliceDelete` (single swamp, summon first, key
      errors `InvalidArgument`), `PatchTreasures` (single swamp, per-key errors are result statuses),
      `PatchTreasuresMany`, `ShiftExpiredTreasuresMany`, `ShiftMatchingTreasuresMany`,
      `PatchExpiredTreasuresMany` (per-entry errors in the response, the RPC itself succeeds), `ShiftByKeys`,
      `ShiftExpiredTreasures`, `ShiftMatchingTreasures`, `PatchExpiredTreasures` (one swamp; the swamp calls
      fail only before they apply anything, `CloneAndDeleteTreasuresByKeys` never fails), every `Increment*`
      (one key, errors `InvalidArgument`), `Destroy` (one swamp, the failing summon is before the destroy),
      `DestroyBulk` (client stream; per-target failures counted in the response, the only error return is the
      client's own `Recv` error). Tests `TestGateway_LaterSwampFailure_NoReplayAfterAWrite` (bufconn client
      with the SDK retry policy; `Set` over swamps A and B with B's summon failing: `OutOfRange`, A summoned
      once; a `Set` of only B still replayed; the same `Delete`: `OutOfRange`, A summoned once) and
      `TestGateway_Uint32SlicePush_UnchangedPushIsRetried` (a push of a present value on a reloaded swamp, then
      a failing key: `ResourceExhausted`). Old code: `Set: max retries exhausted: failed after 5 attempts: ...
      Unavailable desc = swamp later-swamp-fails/realm/sw-2 kept closing` (the same for `Delete`) and
      `Uint32SlicePush: ... code = OutOfRange`.
- [x] 6.33 (review of 6.29) The whole-slice sorts outside `AddAndSort` still read the live treasures per
      comparison (`sort.Slice`, two treasure locks per comparison) on keys a writer changes in place under only
      its treasure guard: the build (`buildBeacon` -> `sortBeaconBy` -> `SortByKey*`, `SortByCreationTime*`,
      `SortByUpdateTime*`, `SortByExpirationTime*`), `ReindexExpiration` and the DESC re-sort at the end of
      `PatchExpired` (`SortByExpirationTimeDesc`). Fix: those eight methods sort on a snapshot
      (`sortBySnapshot` -> `beacon.SnapshotSort`, each key read once, stable, the same order `indexOrders`
      uses) under `b.mu` and still record `sortOrder` (the time-range readers `getTimestampFromTreasure` and
      `findTimeRangeBounds` depend on it); `ReindexExpiration` sorts with `SnapshotSort` too. No live-comparator
      sort is left in the beacon package; the methods stay (interface, tests). Tests
      `swamp.TestBuildBeacon_ReadsEachSortKeyOnce` (key and the three time types, both orders, 200 entries:
      one read per entry and in order), `beacon.TestReindexExpiration_ReadsEachTimeOnce` (n + k reads, ascending,
      `sortOrder` kept) and `beacon.TestTimeSorts_RecordTheirOrder` (a guard, passes on the old code). Old code:
      `the build read the sort keys 3066 times, want 200` and `ReindexExpiration read the expiration times 2174
      times, want 220`.
- [x] 6.34 (pre-existing) A gateway handler panic answered OK: 45 handlers deferred `handlePanic()`, which
      recovered and only logged, so the handler returned its zero values and the client got OK with an empty
      response (a write could be half applied while the client believed it succeeded; a stream ended as if
      complete). Handlers without it (`Heartbeat`, the telemetry RPCs) crashed the whole server on a panic.
      Fix: the per-handler `defer handlePanic()` is gone; `gateway.RecoverUnaryInterceptor` and
      `RecoverStreamInterceptor` (new `gateway_panic.go`), registered in `server.go` as the innermost
      interceptors (`ChainUnaryInterceptor`/`ChainStreamInterceptor` after the logging/telemetry one, which so
      records the failure), recover every handler panic, unary and streaming, log the stack as before and answer
      `codes.OutOfRange` "internal panic in <method>: <value>; the request may be partly applied, do not repeat
      it blindly". The server cannot know whether the request applied anything, so the code is the one the SDK
      client does not retry and does not map to shutdown or not-found (`statusToError` -> `ErrCodeUnknown`), as
      in 6.28/6.32. The handler's defers (`UnlockSystem`, `CeaseVigil`, vigil releases) still run while the
      panic unwinds. `handlePanic` stays only for the subscription event/info callbacks, which run on the
      goroutine of the swamp change (often another client's write) and must not fail that write. The no-op
      `handlePanic()` call inside `SubscribeToInfo`'s deferred cleanup closure (`recover` not called directly by
      the deferred function) is removed. Why interceptors and not named returns: one place covers every unary
      and streaming RPC including future ones and the ones without a recover, versus 45 signature changes where
      a missed one stays silent. Other `recover()` sites checked: `app/server/main.go` `panicHandler` (process
      level, stops the server), `app/panichandler` (`SafeGo*` for background goroutines; `Recover*` unused),
      `app/tools/hydscan` (CLI); none answers a client. `app/core` has none. Tests
      `TestGateway_HandlerPanic_UnaryReachesClientAsError` (bufconn client with the SDK retry policy, `Set`
      with a panicking `summonForWrite`: `OutOfRange`, summoned once, a following `Set` succeeds so the system
      lock was released) and `TestGateway_HandlerPanic_StreamReachesClientAsError` (`DestroyBulk` on a gateway
      without Zeus: `OutOfRange`). Old code (handlers with `defer handlePanic()`, interceptors present): `An
      error is expected but got nil` and `expected: 0xb actual: 0x2` (the stream ended with io.EOF).
- [x] 6.35 (pre-existing, found by the 6.34 review) DestroyBulk ran its targets on bare worker goroutines, so a
      panic there was on no handler stack and stopped the whole server; a panic on the handler goroutine left the
      eight workers waiting on `workCh` forever. Fix: `destroyBulkTarget` recovers a worker panic, logs the stack
      and counts the target as failed (`LastError` "internal panic"); the handler closes `workCh` and the progress
      reporter through `sync.Once` in a defer. Test `TestGateway_DestroyBulk_WorkerPanicIsAFailedTarget` (test hook
      `destroyBulkTargetHook`, nil in production): on the old code the test binary dies with the injected panic.
      Also: `server.TestStop_RightAfterStart_ReleasesPort` was flaky under parallel load (it picked an ephemeral
      port that an outgoing connection could take between Stop and the re-bind check); it now picks a port below
      the ephemeral range. 20 runs in a row green.
- [ ] 6.5 Stress / soak test "to exhaustion": randomized concurrent workload (set, delete, shifts with and without
      cap, uint32 push/delete, increments, idle close, explicit destroy, reload, zero and buffered write intervals,
      in-memory) checked against a model; long runs with -race; no lost acknowledged write, no resurrected delete,
      no hang, no empty swamp file left after an emptying delete.
- [ ] 6.6 Independent review of the phase 6 diff; full test round; bug doc + release note.
- [x] 6.12 (found by 6.5, pre-existing) A summon racing hydra `GracefulStop` must not leave a swamp open after the
      stop returns. `SummonSwamp` checked the shutdown flag only at its start; a summon that passed it created and
      stored its swamp after the stop's close pass, so the stop returned with it open and its acknowledged buffered
      writes and `ShiftByKeys` deletes were never flushed (repro: 13 lost writes, 9 of 200 stops with a swamp left
      open). Done: a creation registers under `creationMu` only while the flag is not set (`beginSwampCreation`) and
      ends after the swamp is in the map; GracefulStop, after setting the flag, waits for the registered creations
      in a second closer (inside the same budget) and closes their swamps. Tests
      `hydra.TestSummonRacingGracefulStop_RefusedAfterShutdown`, `..._CreationInFlightIsClosed` (test hooks,
      deterministic), gateway `TestGateway_Stress_WriteRacingGracefulStopIsPersisted` un-skipped; the soak treats a
      swamp left open after a racing stop as a violation.
- [x] 6.13 (found by 6.5, pre-existing) Data race: `MarkShuttingDown` assigned new `sync.Map` values to
      `eventSubscribers` / `infoSubscribers` while summons, callbacks and subscribe calls read them. Done: the maps
      are cleared in place (`sync.Map.Clear`). Test `hydra.TestMarkShuttingDown_NoRaceWithSubscriberReads` (-race).
- [x] 6.14 (stress test finding, pre-existing) A write that waited for a treasure guard while a delete detached the
      treasure and another write re-created the key wrote into the detached object and was lost (`Uint32SlicePush`
      racing an emptying `Uint32SliceDelete` plus a second push; repro `TestGateway_Stress_PushRacingEmptyingSliceDelete`).
      Fix: `swamp.GuardLiveTreasure` takes the guard and checks that `CreateTreasure` still returns the same object,
      retrying with the live one (bounded, `Aborted` after 1000 attempts; since 6.28 `ResourceExhausted` when the request wrote nothing, else `OutOfRange`). Used by every get-or-create + guard + save
      path: gateway `Set` and `Uint32SlicePush`, the swamp `Increment*` functions (all ten), `PatchFields`. Checked and
      not affected: `Uint32SliceDelete` (re-checks since 6b64e3c), `deleteKeyKeepSwamp` (retries), `PatchExpired`
      (a detached treasure is void, reported KEY_NOT_FOUND, never saved), the shift / `CloneAndDelete*` paths (guarded
      delete with a beacon check), reads (`Get`, filters, `Uint32SliceSize/IsValueExist`, no save). Tests
      `TestGateway_{Uint32SlicePush_DetachedTreasureKeepsPush,Set_DetachedTreasureKeepsLastWrite,
      IncrementInt64_DetachedTreasureKeepsIncrement,PatchTreasures_DetachedTreasureIsPatched}` (deterministic, fail on
      the old code for both write intervals); the stress repro runs by default.
- [x] 6.15 (stress test finding, pre-existing) An in-memory swamp lost a write that raced an emptying delete:
      `DestroyIfEmpty` saw the write and closed instead of destroying, and a close drops in-memory content (repro
      `TestGateway_Stress_WriteRacingEmptyingDelete/in-memory`). Fix: for an in-memory swamp `DestroyIfEmpty` drains the
      vigils, and when the swamp is no longer empty it aborts the teardown (`abortTeardownIfWritten`): closing back to
      0, no closed event, the instance stays in hydra's map; waiters (summon's `WaitForGracefulClose`, `Destroy`, a
      second `DestroyIfEmpty`) wake through `teardownAborted`. A `Close` that arrives during the teardown
      (`closeRequested`) prevents the abort. Persisted swamps keep flush-and-close. Tests
      `hydra.TestAutoDestroy_InMemory{WriteDuringVigilDrainKeepsSwamp,AbortedTeardownThenEmptyIsDestroyed,
      CloseDuringTeardownIsNotAborted,DestroyDuringAbortedTeardown}`; the stress repro runs by default.
      Verification of 6.14 + 6.15: the new tests fail on the old code (except the Close guard), pass -count=20 and
      -race; soak with in-memory swamps and concurrent uint32 ops (5 min, seed 101) clean; seed 202 with -race: no
      model violation, the only race report is the pre-existing `MarkShuttingDown` reassigning `eventSubscribers` /
      `infoSubscribers` (`sync.Map{}`) while a summon reads them (hydra.go, not touched here; open).
- [x] 6.16 (F3, found by the 6.5 soak, pre-existing) A treasure whose value is the zero value of its type (counter
      at 0, `false`, `""`, empty bytes, empty uint32 slice) loads back as void after a reload: gob leaves zero values
      out of the record. The record now carries the content type (`wireModel.ContentType`) and the load puts the
      zero back; old records load exactly as before, older servers skip the new field. Tests
      `treasure.TestTreasure_ZeroValueKeepsItsTypeOnRoundTrip` (+ legacy/golden/downgrade/wire-parity tests),
      `gateway.TestGateway_ZeroValueKeepsItsTypeAfterReload` (every type, both write intervals, EQUAL-to-zero filter),
      repro `TestGateway_Stress_ZeroCounterKeepsItsTypeAfterReload` no longer skipped.

## Deviations

| Date | Planned | Done | Why |
|---|---|---|---|
| 2026-12-03 | 1.2: delete the emptied treasure under the held guard | `Swamp.DeleteTreasureGuarded`; it does NOT destroy the swamp when the last key goes, unlike `DeleteTreasure` | `Destroy` waits for every vigil while the handler still holds the guard a concurrent push (with a vigil) may wait for: a new deadlock. Destroying after the guard release would delete a racing push's value with the files. An emptied swamp now stays (empty) until idle close. Emptying has hung since this code existed on swamps with a non-zero write interval or in memory; with a zero write interval it worked and destroyed the emptied swamp, which no longer happens (review 3.2: open question for Péter). |
| 2026-12-03 | 2.5: ask about serving reads during the drain | Péter: keep refusing (`Unavailable`, SDK retries); comments already say so | Retrying gives correct results; serving would only save latency at shutdown risk. |
| 2026-12-03 | 1.2: keep `Save` then delete | Delete before any `Save` when the slice is empty | With a zero write interval `SaveFunction` releases the guard, so the delete ran unguarded, skipped the delete marker and the key came back on reload (test `..._ZeroWriteIntervalDeleteSurvivesReload`). |
| 2026-12-03 | 1b.2: `DestroyIfEmpty` like `Destroy`, re-check under `s.mu` | It takes the teardown like `Close` (`markClosing`), sets `destroyed` only when it really destroys, and a caller that finds the teardown already owned waits for it to finish instead of returning | The auto-destroy callers release their vigil inside the swamp and their gateway handler releases it once more afterwards. Returning at once (as `Destroy` does for a second caller) let that extra release drop another writer's vigil while the owner was still draining. An explicit `Destroy` that arrives during a close still runs alongside it, as it did with `Close` before. |
| 2026-12-03 | 1b.1: test must fail on the old code | The swamp-level guard test "an emptied swamp is destroyed" was dropped; the gateway test `EmptiedSwampIsDestroyed` covers that outcome and fails on the phase 1 code | A destroy-outcome test at swamp level passes on the old code by design (the old code always destroyed). |
| 2026-12-03 | 1b.5: fix the zero write interval lost update at the right layer | Fixed in the guard (IDs never reset), not in `SaveFunction` | Keeping the caller's guard through the immediate write would deadlock (the writer takes each treasure's guard). Unique IDs make the second release a no-op, the smallest change that restores mutual exclusion. `SaveFunction` still releases the caller's guard, so code after a zero-interval `Save` runs unguarded (side finding, not changed). |
| 2026-12-03 | 1b.6: re-summon or defer the destroy | Deferred the destroy to after the loop; gateway helper `deleteKeyKeepSwamp` | No swamp API change, same pattern as `Uint32SliceDelete`; all keys are deleted in one live instance under the handler's vigil. |
| 2026-12-03 | 1b.2 (Deviations row above): an explicit `Destroy` during a close still runs alongside it | Review 1b.4: when `DestroyIfEmpty` chose the close, a later `Destroy` waits for it and returns `false`; gateway `Destroy`/`DestroyBulk` summon again and destroy the fresh instance. `CloneAndDeleteMatchingTreasures` releases `capMu` before the auto-destroy | A `Destroy` on that stale instance sent a second closed event (can drop the next instance from hydra's map) and deleted the files the next instance loads. This pair was safe before the branch (the auto-destroy always destroyed). `capMu` held through the vigil drain deadlocked with a second Cap-bearing caller waiting for it with its vigil (pre-existing, same with `Destroy`). Close/idle vs `Destroy` is unchanged (pre-existing). |
| 2026-12-03 | 1b.7: deterministic test | A `beforeWait` test hook field on the vigil struct (nil in production) | The window between the count check and `Wait` cannot be hit reliably from outside; the hook makes the test fail on every run of the old code. |
| 2026-12-03 | 1b.8: a stale `Destroy` returns `false` | It returns whether the close path destroyed the swamp: `true` when the close found it emptied and destroyed it, `false` when it flushed | Returning `false` after a destroy would make the gateway summon a new empty swamp only to destroy it again. Also supersedes the 1b.2 row: an explicit `Destroy` that arrives while `DestroyIfEmpty` drains no longer takes the teardown over; it waits and reports the outcome. |
| 2026-12-03 | 1b.9: every close that finds the swamp empty destroys it | Only a swamp emptied by a delete in this instance (`emptiedByDelete`); only those closes wait for the vigils | `Load` leaves a swamp empty when it cannot read its file (open or index error, logged only), so a count of 0 alone would let a close delete a file full of data. A never-written swamp and every swamp without a delete keep the old close (no file, no vigil wait). Pre-existing empty files (all keys deleted by an older version) are not removed. |
| 2026-12-04 | 6.1: a partial load is fatal | Torn-write recovery kept: skipped damage is fatal only when no live entry is left and the damage is not a torn last block write (all zeros, or one block cut short at EOF). A swamp with live entries left after skipping damage still loads (file rewritten from the valid blocks), as since v3.19.9. V1 chunk files that read but do not decompress stay skipped; open/read errors are fatal | A crash during a block write is normal and must not lock the swamp; middle damage that keeps data was the intentional design of cbca836/fd3ff30. An explicit `Destroy` of an unreadable swamp now fails with `Internal` too (summon refuses); the file has to be removed by hand. |
| 2026-12-04 | 6.2: when a vigil never drains during GracefulStop, proceed as the budget logic does | The close waits at most until GracefulStop start + 30 s (`gracefulStopVigilWait`), logs the swamp name and the active count, and then flushes as every close did before; the budget logic is unchanged | Blocking the close worker until the budget runs out would leave that swamp unflushed at exit, losing every buffered write of it, not only the stuck writer's. Flushing after the bound loses at most a save the stuck holder makes after the flush (the pre-6.2 behaviour). An emptied swamp is flushed, not destroyed, in that case. Idle eviction and plain `Close` wait without a limit (like `Destroy`), with a loud log after 10 s. |
| 2026-12-04 | 6.2: test a write holding a vigil across an idle eviction | Covered by the 6.3 test `TestIdleClose_ExtraReleaseDoesNotHideLiveWriter` | The idle eviction decides only with no active vigil, under the `closeMutex` that `summonSwampForWrite`'s `IsClosing` check also takes, so a correctly counted writer can never hold a vigil across it. The only way across is a hidden vigil (negative count), which 6.3 fixes. |
| 2026-12-04 | 6.3: every BeginVigil has exactly one CeaseVigil | Ownership model: the swamp never touches the caller's vigil; `DeleteTreasure` and `CloneAndDelete*` no longer destroy an emptied swamp, the caller does it after its release (`DestroyIfEmpty`). A direct swamp user that skips it leaves no file either: the next close of an instance a delete emptied destroys it. Existing swamp/hydra tests that relied on the in-swamp auto-destroy now call `CeaseVigil` + `DestroyIfEmpty` like the gateway | Destroying needs every vigil gone, so it cannot run inside a call whose caller holds a vigil; an idempotent per-call token would need an interface change to pass it into the swamp. The gateway outcome (destroyed when empty, closed with a flush when a write raced in) is unchanged. |
| 2026-12-04 | 6.3: test that the old code hides a live writer | The extra release is made directly in the test (vigil and swamp level) | Since 1b.2 (`DestroyIfEmpty` waits for the teardown before returning), the handler's second release lands only on a torn-down instance, so through the gateway the negative count could no longer hide a live writer on v3.19.11; before v3.19.11 a second `Destroy` returned at once and the extra release could drop a live writer's vigil. The per-path gateway test fails on the old code for the shift paths (count -1); `Delete` and `Uint32SliceDelete` already released once and pass on the old code too (regression guards). |
| 2026-12-04 | 6.12: re-check the flag after creation, or wait for creations | Both halves: a creation that starts after the flag is refused (`ErrorHydraIsShuttingDown`, gateway `Unavailable`), one that registered before the flag finishes and is closed by a second GracefulStop closer (`swamp-closing-after-creations`), which runs only when a creation was in flight | Refusing alone leaves a creation that already passed the check; waiting before the first close pass would delay every swamp's close behind a slow load. A swamp handed out from the in-flight creation is safe for writes: the write path takes its vigil and re-checks `IsClosing`, and the close waits for the vigil until the vigil deadline. Test hooks `afterShutdownCheck` / `duringSwampCreation` (nil in production) make the race deterministic, like 1b.7. |
| 2026-12-04 | 6.13: Range+Delete or an atomic pointer | `sync.Map.Clear` (Go 1.23+) | Same effect as the reset, concurrency-safe, no type change for the readers. |
| 2026-12-04 | 6.14: fix the stale-object pattern the same way as `Uint32SliceDelete` | One helper, `swamp.GuardLiveTreasure`, checks with `CreateTreasure` instead of `GetTreasure` | The write paths get-or-create: the live object may be the in-flight one from `CreateTreasure`, which `GetTreasure` does not see. A detached object never passes the check, so `SaveFunction`'s re-add path for detached objects is no longer reached from these paths. |
| 2026-12-04 | 6.15: abort the teardown of an in-memory swamp a racing write filled again | Abort only for in-memory swamps in `DestroyIfEmpty`; persisted swamps keep the close with a flush. `WaitForGracefulClose` returns nil (not an error) when the swamp is not closing, so a summoner woken by an abort looks the swamp up again and gets the live instance. `Destroy` re-sets `closing` under `closeMutex`, because an abort can reset its lock-free store | The persisted close is correct (the write is flushed and reloaded) and covered by the 1b tests; an abort there would only save a reload and add the new state to the shutdown path. No abort when a `Close` asked for the teardown meanwhile: GracefulStop's `Close` returns at once when another path owns the teardown and relies on it to close the swamp. Idle eviction and `Close` of an in-memory swamp still drop its content, by design. |
| 2026-12-04 | 6.16: fix the zero value lost on reload | A `ContentType` field in a gob wire struct that mirrors `Model` (no format marker byte, no migration); records written before the fix that lost their zero stay void | gob matches fields by name, so old records decode unchanged (type 0 = void, nothing restored) and older servers ignore the new field. The lost type cannot be recovered from an old record (the bytes of an int64 0, `""` and `false` are identical), so those keys stay void until the next write. `-0.0` still loads as `+0.0` (gob compares floats with `== 0`). The soak harness keeps its void-counter tolerance (`HYDRAIDE_STRESS_STRICT_ZERO`) because swamps written before the fix can still hold such keys; strict mode is expected to pass on new data. |
| 2026-12-04 | 6.8: let the server `Delete` answer per swamp instead of aborting | SDK-only: grouped delete, and on its failure one retry per swamp of that group; the server still aborts on the first swamp it cannot open | `DeleteResponse.SwampDeleteResponse.ErrorCode` only has `SwampDoesNotExist`; reporting a load failure per swamp needs a new enum value (a proto change), and answering it as "does not exist" would make the SDK save over a refused swamp. A repeated delete of the same keys is harmless; when the context is gone, the group's swamps are reported failed without retries. |
| 2026-12-04 | 6.9 (i): a zero-filled body of the first block is a torn write | The same rule for any block at the tail and for any damaged region in the middle | It is the same crash shape wherever the append happened; with 6.10 a last block cut this way would otherwise lock a swamp that still has live data. |
| 2026-12-04 | 6.9 (ii): a file cut inside its V3 swamp name is recoverable | Only when the header records no block and no entry (as `createNewFile` writes it), the name length matches the expected name, and the name bytes present are zero or a prefix of it | A file that was closed with blocks and then truncated into its name is not that crash and stays fatal (`fatal: cut inside the swamp name` unchanged). |
| 2026-12-04 | 6.10: only a torn tail may still be repaired | Damaged regions in the middle are classified with the same torn-write rules (`DamagedRegion` in `RecoveryStats`); a torn region in the middle is still skipped and the file rewritten | A crash mid-append followed by later sessions appending leaves exactly that (the shape the v3.19.9 resync was built for); refusing it would lock swamps whose dropped bytes never held stored data. A complete block with a bad checksum, in the middle or at the tail, is fatal. |
| 2026-12-04 | 6.10: `SalvageFile` in the chronicler v2 package | `v2.SalvageFile(path, maxBlockSize)` in `chronicler/v2` (the storage-format package) | It needs only the reader, the region rules and `CompactFromIndex`, no chronicler state; a hydraidectl command can call it without a chronicler. |
| 2026-12-04 | 6.11: every rewrite path applies the Load rule | The V1 to V2 migrator is not changed | It writes a new V2 file from V1 data and only reads it back to verify the keys; it never rewrites a V2 file from the skipping walk. The read-only walkers (explorer scanner, hydraidectl inspect/stats) do not rewrite either. |
| 2026-12-04 | 6.11: a close must still finish without data loss | After a refused compaction the chronicler stops inline compaction for the rest of that session (`damageFound`); `ForceCompaction` still tries | Every inline retry would read the whole file and fail the same way on each Write. The file keeps all writes; the next Load refuses the swamp (6.10) and `SalvageFile` is the way back. |
| 2026-12-04 | 6.17: suspects were the zero-interval try-lock skipping a flush, `SaveFunction` releasing the guard, writes landing during the close drain, the refused file pointer callback, summoners reloading early | The cause was concurrent flushes writing in the wrong order; the flushes now wait for each other instead of skipping | The "try-lock" never skipped anything (it returned only from its closure); skipping would also break the zero-interval promise that `Save` returns with its value on disk. The file pointer callback error stays allow-listed: chronicler v2 sets the file name under the guard before the callback, so nothing depends on it. |
| 2026-12-04 | 6.18: likely a destroyed instance's folder cleanup running after the next instance's `MkdirAll` | The destroy belonged to a second live instance of the same swamp, created by a broken summon gate; fixed in hydra's summon, plus `ensureWriter` recreating the folder | Destroy and the map removal were already ordered for one instance; only a second, parallel instance could remove the folder under a live one. A writer that cannot write logs loudly instead of retrying (reasons in 6.18). |
| 2026-12-04 | 6.19: incremental value maintenance uses the build's comparator | Also re-files a value / `ModifiedAt` / `CreatedAt` change of an existing key, re-sorts the shared value pair when a read asks for another value type, and lets `GetBeacon` serve every value type | With the comparator alone the index still went out of order on every update (int64 too), and the recorded type would have kept a stale order for a second value type. Cost: a value update on a swamp whose value index is built now sorts that index (as inserts always did). A treasure whose content is not of the index type (void, other type) sorts the same in both paths, as before: the int64 sort refuses the whole index, the other comparators treat it as equal to every value (not changed, see "Open for a later release"). |
| 2026-12-04 | 6.20: one rule for a non-matching value in every value comparator | Plus the 22 hand-written comparators replaced by one generic `sortByValue` (values read once per sort, stable, `cmp.Less`) | The old comparators differed (int64 refused, the others returned false both ways); one function is the only way they cannot drift again. Side effects: a float NaN now sorts first instead of breaking the order, and equal values keep their positions across incremental re-sorts. |
| 2026-12-04 | 6.22: put the expiration re-file under `beaconBuildMu` | Also `deleteTreasureFromBeacons` | Same race class, found while checking the lock discipline: a delete between the build halves left the deleted key in the DESC half. Shift paths remove through the beacon itself and were not changed. |
| 2026-12-04 | 6.23: re-file only when the sort key really changed (old key captured before the mutation), and make a one-key re-file cheap (remove + binary-searched insert), also for inserts | The entry is checked against its neighbours (`beacon.InOrder`); a save that keeps the key costs no sort, one that breaks the order sorts that index whole (as 6.19 did), inserts sort as on `main` | The callers mutate the live object the indexes hold before `Save`, so `SaveFunction` never sees the old key (capturing it would mean a snapshot in every setter); an entry whose neighbours still bracket it is in order whatever its old key was. The binary-searched insert was implemented and dropped: it relies on the rest of the slice being sorted by current keys, which a concurrent writer's not yet saved change breaks, and it can then misplace an entry permanently (example in 6.23). Making it safe needs the filed sort key stored per entry (memory per index entry, every beacon removal path touched): a follow-up if a real key change on a large built index proves too slow. Ties: a full stable sort as before. |
| 2026-12-04 | 6.26: a code the SDK does not treat as shutdown and a client can retry | `codes.ResourceExhausted`, no SDK change | `Unavailable` is the shutdown answer (SDK: `ErrCodeConnectionError`), `Internal` reads as a database error; `ResourceExhausted` is in the client retry policy and maps to no shutdown code. A final failure is `ErrCodeUnknown` with the message; a dedicated SDK code would need an SDK release, not worth it for a conflict that needs 1000 consecutive replacements of one key. |
| 2026-12-04 | 6.27: one value index pair per requested type | As planned; an unknown beacon type now gets an error from `findInValueBeacon` (it used to build the shared pair with a key sort) | A per-type slot needs a valid type; the gateway only passes the proto index types. |
| 2026-12-04 | 6.28: a retryable code only while nothing was written (review suggested e.g. `Internal`) | `ResourceExhausted` when nothing was saved, `codes.OutOfRange` once a key was saved; no SDK or proto change | `Internal` and `Unknown` are in the SDK retry list; `FailedPrecondition` is "swamp not found" for `Uint32SlicePush`, `NotFound`/`AlreadyExists` mean a key state, `DataLoss` claims corruption, `Aborted` is shutdown. `OutOfRange` has no SDK meaning (`ErrCodeUnknown` + message). Per-key failure reporting would need a proto status; omitting the failed keys from the response would read as success. |
| 2026-12-04 | 6.29: snapshot sort for `AddAndSort` (and the 6.23 fallback) | Also the `refileInIndex` out-of-order fallback sorts on a snapshot (`SortWith`); `buildBeacon` keeps `sortBeaconBy` (key/time `sort.Slice` with live reads, unstable, pre-existing; moved to the snapshot sort in 6.33) | The build runs once under `beaconBuildMu` on a fresh beacon; changing those pre-existing methods was out of scope. |
| 2026-12-04 | 6.32: fix the swamp-level failures of `Set` after a write (review named `Set` and asked to check the other multi-item writes) | Also the multi-swamp `Delete`; `savedAny`/`pushedAny` only on a real change | `Delete` had the same shape (a later swamp failing with a retried code after earlier keys were deleted). The other multi-item handlers either fail only before applying anything or report per-entry errors in a successful response. |
| 2026-12-04 | 6.33: move the build, `ReindexExpiration` and the `PatchExpired` DESC sort to the snapshot sort (`orderFor(...).sort` / `SortWith` suggested) | The eight key/time `SortBy*` methods sort on a snapshot themselves (`sortBySnapshot`, the same `beacon.SnapshotSort` as `indexOrders`) and keep `sortOrder`; `sortBeaconBy` unchanged | `SortWith` does not set `sortOrder`, and the methods are part of the beacon interface and its tests; changing their bodies moves every caller (build, `PatchExpired`) at once. Removing them would only move the same code. |
| 2026-12-04 | 6.34: named returns with `handlePanic(&err)` or interceptors | Interceptors; DestroyBulk's raw worker and progress goroutines are not covered (a panic there still crashes the server, pre-existing, not a swallow-as-success) | One recover for every RPC, also the ones that had none; named returns would change 45 signatures and miss future handlers. |
| 2026-12-04 | 6.31: value index pairs are never dropped | Kept as is, documented | Dropping an unused pair needs a usage clock and a rebuild cost on the next read; up to 11 pairs per swamp is the bound (one per value type actually read). A follow-up if a swamp is read by many value types. |
