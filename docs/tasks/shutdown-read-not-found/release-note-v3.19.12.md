What's up HydRAIDERS,

v3.19.11 fixed reads during restarts. For this one we went hunting: a randomized stress test that runs every operation against a reference model, with racing restarts, deletes, destroys, idle closes and the race detector on. It found bugs that were there for a long time, some of them since the first open-source release. All of them are fixed here, each with a test that fails on the old code.

## Lost or wrong data

- A write could be lost when it raced a delete and a re-create of the same key (Set, increments, slice push, patch).
- A write could be lost when a swamp closed under it, or when the server stopped while a swamp was being opened.
- On zero write interval swamps, two flushes could overlap and a re-created key was gone after a reload.
- One swamp could get two live copies after a close; writes into the replaced copy were lost.
- In-memory swamps could lose a write that raced the delete of their last key.
- A value equal to its type's zero value (0, "", false, empty slice) came back without a type after a reload, so filters like `== 0` never matched it. New writes keep the type. Keys written by older versions stay as they are until their next write.
- A write with an empty value (`omitempty` value field) kept the old value. It now clears it.

## Damaged files are refused, never shown as empty

- A swamp file that could not be read, or had a damaged block, loaded as empty or partly empty. It is now refused with an error. Torn writes from a crash are still recovered as before.
- Compaction and V2 migration stop on a damaged block instead of dropping it.
- Before you upgrade: check your data folder with the new read-only scanner, `go run ./app/tools/hydscan -root <data dir>` from the repository. It opens every `.hyd` file read-only and reports what the new server would refuse. If a swamp is refused after the upgrade, it was already damaged; the error names the file.

## Indexes

- Reads in value order came back out of order after writes for every value type except int64, and shifts by a non-int64 value index failed.
- A value index over keys without a value of that type had no order, and the int64 index grew on every read.
- Index upkeep is cheap again: a save that does not change a sort key does not re-sort anything.

## Server and errors

- A handler panic answered OK with an empty response. It now answers an error (`OutOfRange`, not retried by the SDK). A panic in a `DestroyBulk` worker no longer stops the server.
- A request that already saved part of its keys never comes back with a code the client retries, so a retry can not write the same keys twice.
- Close, destroy and shutdown wait for running calls, and a stop never leaves a swamp open.
- Data races at shutdown are gone.

## Go SDK v3.6.1

- `ProfileSaveBatch`: one swamp the server could not open no longer stops the whole batch.
- `ProfileSave` and `ProfileSaveBatch` report errors of their delete step instead of dropping them.
- `DestroyBulk` sums the counts of every server, `Subscribe` reports a failed read of existing data, `Heartbeat` and the lifecycle calls return specific error codes.

## hydraidectl v2.7.1

- `compact` and `migrate-v2-format` refuse a damaged file instead of rewriting it without the damaged block.

## Claude Code plugin

No plugin changes in this release.

## How to upgrade

- Server: `docker pull ghcr.io/hydraide/hydraide:3.19.12` and restart the instance, or `hydraidectl upgrade`.
- Go SDK: `go get github.com/hydraide/hydraide/sdk/go/hydraidego/v3@v3.6.1`. Older SDKs keep working with this server.

Details: `docs/bugs/2026-12-03-shutdown-read-swamp-not-found.md`.

That's it for now.

Péter
