# Changelog

All notable changes to slopack are listed here. Versions follow [Semantic Versioning](https://semver.org/); until 1.0, and in alpha releases especially, the archive format, flags, and reports may change.

## Unreleased

## 0.1.0-alpha.1

### Added

- `inspect`, `snapshot`, `verify --level integrity`, and `restore` for a Docker Compose project.
- Archives encrypted to post-quantum age recipients, with extraction limits and checks against hostile archives.
- Capture and restore of the project files (`source.filesystem`), its Git repository (`source.git`), secret files (`secrets.files`), one PostgreSQL database (`db.postgresql`), and named Docker volumes (`storage.docker-volume`).
- Checks of the Compose configuration: unsupported keys block a snapshot, and what lives outside the project is reported as a manual action.
- Reports as text or JSON, with stable error codes and exit codes; see [docs/error-codes.md](docs/error-codes.md).
- Release builds for Linux, macOS, and Windows on amd64 and arm64, with checksums, SBOMs, a Sigstore signature, and build provenance.
