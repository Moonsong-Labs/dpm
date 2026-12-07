# Release of Dpm

Unreleased Changes since last tagged release (1.1.3)

## Fixes

- Git `.dar` dependencies are now verified before they are reused from the cache. `dpm` records the SHA-256 of each `.dar` it caches (repository files and release assets) in a `.digest` file next to it. `dpm install package`, `dpm update` and `dpm add dar` fetch the file again when it no longer matches that digest, or when it was cached by an older `dpm` that recorded none. `dpm build` and `dpm resolve` never fetch, so they report the mismatch and ask for `dpm install package`. With `DPM_LOCKFILE_ENABLED=true`, a git `.dar` is also checked against its digest in `dpm.lock`.
- Git `.dar` dependencies on github.com (`git:github.com/<owner>/<repo>#<ref>?path=<file>.dar`) no longer clone the repository. `dpm` resolves a branch or tag to its commit, downloads that one file over HTTPS and accepts it only when it hashes to the git blob id GitHub reports for that path at that commit. The cached file, its path and the commit pinned in `daml.yaml` are the same as before. `dpm` falls back to cloning, as before, for other hosts and whenever the download fails or can't be verified (GitHub API rate limit, network error, file stored with Git LFS).

## Additions

## Removal / Deprecated
