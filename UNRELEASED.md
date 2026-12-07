# Release of Dpm

Unreleased Changes since last tagged release (1.1.3)

## Fixes

- Git `.dar` dependencies are now verified before they are reused from the cache. `dpm` records the SHA-256 of each `.dar` it caches (repository files and release assets) in a `.digest` file next to it. `dpm install package`, `dpm update` and `dpm add dar` fetch the file again when it no longer matches that digest, or when it was cached by an older `dpm` that recorded none. `dpm build` and `dpm resolve` never fetch, so they report the mismatch and ask for `dpm install package`. With `DPM_LOCKFILE_ENABLED=true`, a git `.dar` is also checked against its digest in `dpm.lock`.

## Additions

## Removal / Deprecated
