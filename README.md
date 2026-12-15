# slopack

Git saves your code. slopack saves your entire project.

slopack is a local-first CLI for portable, encrypted, verifiable snapshots of a software project: source, data, configuration, secrets, and the execution environment, with an explicit report of what can and cannot be restored.

**Status:** early development. `inspect`, `snapshot`, `verify --level integrity`, and `restore` work for a Docker Compose project with one PostgreSQL database, named volumes, files, and secret files. `inspect` does not compare the files with the running containers or estimate sizes yet. Passphrases and starting the restored application are not implemented. Some documents in [docs/](docs/) describe planned contracts.

## Module

`github.com/getslopack/slopack`

## Install

Alpha releases are on [GitHub Releases](https://github.com/getslopack/slopack/releases), for Linux, macOS, and Windows on amd64 and arm64. The archive format, flags, and reports may change between alpha releases. macOS binaries are signed and notarized.

Check a download before you run it. `checksums.txt` is signed with [Sigstore](https://www.sigstore.dev/) by the release workflow, and every archive has build provenance and an SPDX SBOM:

```bash
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/getslopack/slopack/\.github/workflows/release\.yml@refs/tags/v'
sha256sum --ignore-missing -c checksums.txt
gh attestation verify slopack_0.1.0-alpha.1_linux_amd64.tar.gz --repo getslopack/slopack
```

Or build from a checkout, below.

## Requirements

Go 1.27 or newer to build. Docker with Compose v2 to snapshot and restore a project, and [age](https://github.com/FiloSottile/age) v1.3 or newer to create keys. The first snapshot or restore of a named volume pulls slopack's helper image; see [docs/compatibility.md](docs/compatibility.md#docker-volumes).

## Build

```bash
go build -o slopack ./cmd/slopack
./slopack
```

## Use

Archives are encrypted to post-quantum age recipients. Keep the identity file outside the project:

```bash
age-keygen -pq -o ~/keys/app.agekey
age-keygen -y ~/keys/app.agekey > ~/keys/app.recipients
```

`inspect` shows what a snapshot would capture, what it would leave out, and the `.slopack.yaml` that resolves a problem. It needs the `docker` CLI but not a running daemon, and it writes nothing:

```bash
slopack inspect --project-dir .
```

With the project's services running:

```bash
slopack snapshot --project-dir . --output ../app.slopack --recipients-file ~/keys/app.recipients
slopack verify ../app.slopack --identity ~/keys/app.agekey
```

Restore into a missing or empty directory. Without a terminal, a restore runs only with `--approve` and the `plan_id` of a dry run, so that an agent approves exactly the plan it was shown:

```bash
slopack restore ../app.slopack --target ../app-restored --identity ~/keys/app.agekey --dry-run --json
slopack restore ../app.slopack --target ../app-restored --identity ~/keys/app.agekey --approve <plan_id>
cd ../app-restored && docker compose up --detach
```

The Compose project name of the restore comes from the target directory's name, or from `name:` in the compose file. Restore refuses a name Docker already uses, so restore next to the original under another directory name.

`.slopack.yaml` configures the project; see [docs/config.md](docs/config.md). slopack keeps its lock and operation journal in `.slopack/` in the project and never puts it in an archive. Add `.slopack/` to the project's `.gitignore`.

Every command prints a report, or JSON with `--json`, and exits with 0 (passed), 1 (failed), 2 (bad input), 3 (blocked, nothing changed), or 4 (partial). See [docs/error-codes.md](docs/error-codes.md).

## Test

```bash
go test -race ./...
SLOPACK_DOCKER_TESTS=1 go test ./...   # also against Docker; needs the postgres:17-alpine and busybox:1.37 images
```

## License

[MIT License](LICENSE). Copyright 2026 Simon Hudishkin.

## Security

slopack is designed to handle secrets and access to a local Docker daemon. Report vulnerabilities privately. See [SECURITY.md](SECURITY.md).

Do not commit age identities, `.env` files, database dumps, `.slopack` archives, or registry credentials.
