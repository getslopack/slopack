# Changelog

All notable changes to slopack are listed here. Versions follow [Semantic Versioning](https://semver.org/); until 1.0, and in alpha releases especially, the archive format, flags, and reports may change.

## Unreleased

### Added

- `snapshot --mode portable` puts the image of every service into the archive with `docker save`, and a restore loads and names them without a registry. Every snapshot now records the services' images, and a restore checks them before it writes anything: a missing image or one for another platform blocks it, even in a dry run.

### Changed

- Archives are now `format_version` 2: the manifest records what the snapshot could not keep, RESTORE.md lists it, and a restore reports it again as manual actions, so its result is `partial`. 0.1.0-alpha.1 cannot read these archives and says which format it needs; archives from 0.1.0-alpha.1 still restore.
- `source.git` keeps every stash entry, not only the latest, and the warning `git.stash_truncated` is gone.
- `runtime.compose` is at `payload_version` 2; archives of 0.1.0-alpha.1 still restore.
- On Windows, files that Git tracks as executable are recorded with executable bits, so a restore on Linux or macOS keeps scripts runnable.

## 0.1.0-alpha.1

### Added

- `inspect`, `snapshot`, `verify --level integrity`, and `restore` for a Docker Compose project.
- Archives encrypted to post-quantum age recipients, with extraction limits and checks against hostile archives.
- Capture and restore of the project files (`source.filesystem`), its Git repository (`source.git`), secret files (`secrets.files`), one PostgreSQL database (`db.postgresql`), and named Docker volumes (`storage.docker-volume`).
- Checks of the Compose configuration: unsupported keys block a snapshot, and what lives outside the project is reported as a manual action.
- Reports as text or JSON, with stable error codes and exit codes; see [docs/error-codes.md](docs/error-codes.md).
- Release builds for Linux, macOS, and Windows on amd64 and arm64, with checksums, SBOMs, a Sigstore signature, and build provenance.
