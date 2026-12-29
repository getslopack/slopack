# Slopack CLI guide

For your first backup, follow [Save a project](../README.md#save-a-project) and [Restore a project](../README.md#restore-a-project). Run `slopack --help` for the full command list.

- [Installation options](#installation-options) and [download verification](#verify-a-download)
- [Choose what to save](#choose-what-to-save)
- [Take a local checkpoint](#take-a-local-checkpoint)
- [Use another key or a passphrase](#use-another-key-or-a-passphrase)
- [Check an archive](#check-an-archive)
- [Sign an archive](#sign-an-archive)
- [Restore or extract files](#restore-or-extract-files)
- [Build and test](#build-and-test)

## Installation options

The [installer](../README.md#install) checks the download's checksum and puts the binary in `~/.local/bin` by default. To choose a release or a different directory, use one of these commands.

```sh
curl -fsSL https://get.slopack.dev/install.sh | sh -s -- v0.1.0-alpha.5
curl -fsSL https://get.slopack.dev/install.sh | SLOPACK_INSTALL_DIR=/usr/local/bin sh
```

If you're upgrading from alpha.4 or earlier, [update each restore machine and any client that prunes shared history](compatibility.md#upgrading-to-010-alpha5) before creating new snapshots. Older clients can't restore the new file trees. Older archives still open with artifact-level checks and a `verify.no_file_inventory` warning. Make a fresh snapshot for per-file checks.

## Verify a download

Download the archive, `checksums.txt` and `checksums.txt.sigstore.json` from the same [release](https://github.com/getslopack/slopack/releases). In the download directory, check the signed checksums and the archive's build provenance. Replace the filename in the last command with the one you downloaded.

```sh
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/getslopack/slopack/\.github/workflows/release\.yml@refs/tags/v'
sha256sum --ignore-missing -c checksums.txt
gh attestation verify slopack_0.1.0-alpha.5_linux_amd64.tar.gz --repo getslopack/slopack
```

The [release workflow](releasing.md) also publishes an SPDX SBOM for each archive. The macOS binaries are signed and notarized.

## Choose what to save

Run `slopack inspect` in the project directory to see what the snapshot would include, any gaps and suggested configuration changes. Inspection needs no key and can run with Docker stopped. Most projects need no configuration. To customize capture, use [`.slopack.yaml`](config.md).

`slopack snapshot` creates a timestamped file beside your project, such as `../app-20261216-120000.slopack`. The examples below use `--output ../app.slopack` for a predictable name. Choose a new filename for each snapshot.

### Docker Compose

Start the services before taking a snapshot. Slopack uses the [Compose files, environment and profiles](compatibility.md#which-compose-files) of the running stack. To select a different combination, use `--compose-file`, `--env-file` and `--profile` with both `inspect` and `snapshot`.

- Slopack captures local named volumes and makes logical dumps of recognized PostgreSQL, MySQL and MariaDB servers. See [WordPress examples](config.md#mysql-and-mariadb). Docker pulls a [helper image](compatibility.md#docker-volumes) the first time it copies a volume.
- If the report flags an [unsupported database or external connection](compatibility.md#database-detection), the snapshot stays `partial` even if all archived files pass verification. Back up that database separately. You can [declare a rebuildable Redis cache](config.md#unsupported-databases-and-redis-caches).
- A live snapshot leaves services running. If a database and its uploads need to agree, pause external writes and use [`--consistency quiesced`](compatibility.md#quiesced-snapshots) to stop Compose writers temporarily.
- By default slopack records image digests. Add `--offline` to include the images themselves, for example when an image exists only on your machine. Allow extra disk space for the images. The old flag `--with-images` works until 1.0.

```sh
slopack snapshot --output ../app.slopack --consistency quiesced
```

### Projects without Docker

For [Node.js, Python, Go, Ruby and static sites](compatibility.md#stacks-without-docker), slopack records toolchain versions and install, build and start commands. It can also capture [SQLite databases](compatibility.md#sqlite) while the app runs. Use `--offline` to include dependencies.

Restore uses [mise](https://mise.jdx.dev) and runs the project's commands directly on your machine. Only restore archives you trust. Boot and application verification use Docker by default. The `--on-host` option runs those checks without isolation.

### Project files

Slopack preserves Git history and staged changes. It includes untracked and Git-ignored files unless [capture rules](archive-format.md#file-trees) exclude them. If Git is unavailable for an existing repository, or if the project contains a nested repository, back up any missing history and index separately.

To block capture when a critical file is missing or excluded, list it under [`source.required`](config.md#fields). Requiring a directory alone allows it to be empty.

```yaml
config_version: 2
project: demo
source:
  required: [src/main/java/Main.java, assets/logo.svg]
```

Add `.slopack/` to `.gitignore`. It holds a lock and a small journal and is excluded from snapshots. Keep private keys, `.env` files, database dumps and archives out of Git.

## Take a local checkpoint

Checkpoints are experimental. Use one before a migration or a bulk edit. In a running Compose project, capture a checkpoint and list the saved IDs.

```sh
slopack checkpoint "before auth migration" --consistency quiesced
slopack history
```

Use the ID printed by `checkpoint` to review the saved report or restore a copy. Check warnings and coverage before making changes. Labels appear in reports, so keep secrets out of them.

```sh
slopack show cp_012345abcdef
slopack restore cp_012345abcdef --to ../auth-recovered --start
```

Omit `--consistency quiesced` for a live snapshot without a cross-resource consistency guarantee. Each checkpoint checks archive integrity. To test startup, run `slopack verify ARCHIVE --level boot` with the archive path printed by `checkpoint`. See the [recovery test](../tests/fixtures/compose-recovery/README.md) or [local pilot](checkpoint-pilot.md).

Each checkpoint stores a full encrypted archive and report under `$XDG_STATE_HOME/slopack/checkpoints`, normally `~/.local/state/slopack/checkpoints`. Keep that directory and the key outside your project. History belongs to the physical project path. If you moved or deleted the original, pass `--project-dir /original/physical/path` to both `history` and `restore`.

Slopack never prunes automatically. Use `slopack pin ID` to retain a checkpoint and `slopack unpin ID` to release it. Review eligible IDs and archive sizes with `slopack prune --dry-run`. The command `slopack prune --delete ID` permanently deletes one eligible checkpoint.

Both prune commands check integrity, file inventories, the host platform and the restore plan without starting the app. Only older, unpinned checkpoints are eligible. A partial capture, a legacy tree without an inventory or an unsupported resource cannot replace the last usable checkpoint.

## Use another key or a passphrase

The default snapshot creates a private [age](https://age-encryption.org) key in `~/.config/slopack/key.agekey` or `$XDG_CONFIG_HOME/slopack/key.agekey`. Run `slopack key` for its path and public recipient. Keep a separate backup of the private key. Losing it makes archives encrypted only to that key unreadable.

To save a project for someone else, use their public key with `--recipient` or their recipients file with `--recipients-file`. They can generate a key pair with age 1.3 or newer and share just the recipients file.

```sh
age-keygen -pq -o ~/keys/app.agekey
age-keygen -y ~/keys/app.agekey > ~/keys/app.recipients
```

Use the public file on the machine taking the snapshot and the private key on the machine opening it.

```sh
slopack snapshot --output ../app.slopack --recipients-file ~/keys/app.recipients
slopack restore ../app.slopack --target ../app-restored --identity ~/keys/app.agekey
```

For a passphrase, add `--passphrase` to `snapshot`, `verify`, `restore` and `extract`. The prompt reads directly from a terminal. Scripts and agents should use keys.

## Check an archive

```sh
slopack verify ../app.slopack
```

The default integrity check decrypts the archive and checks its contents against the encrypted inventory, including paths, sizes and SHA-256 hashes for regular files. It does not start the app.

To test startup, review the plan and then approve it using the plan ID from the dry run.

```sh
slopack verify ../app.slopack --level boot --dry-run
slopack verify ../app.slopack --level boot --approve PLAN_ID
```

For Compose, the boot check restores a temporary project, imports the data, starts services and waits for health checks. The sandbox publishes no ports and blocks outbound traffic unless you add `--allow-network`. Slopack refuses configurations it cannot isolate, such as privileged services, Docker socket access and external bind mounts. It removes the temporary directory, containers, networks and volumes afterwards. Images loaded from an offline archive remain in Docker.

For application checks, add HTTP requests, commands or SQL queries under [`checks`](config.md) before capture. Run `slopack verify ../app.slopack --level application` to run them in the sandbox. The approval plan lists the checks.

## Sign an archive

Anyone with your public encryption key can create an archive for you. To identify its author, use `--sign` with your Git SSH signing key or specify a key with `--sign-key ~/.ssh/id_ed25519.pub`. The private key stays in ssh-agent or on its hardware key.

```sh
slopack snapshot --output ../app.slopack --sign
slopack verify ../app.slopack --signer github:alice --require-signature
```

Trusted keys go in `~/.config/slopack/allowed_signers` in Git's format. You can also use a GitHub user's keys as shown above. Both `verify` and `restore` report the signer and reject invalid signatures. `--require-signature` also rejects unsigned archives and unknown signers. Add `--detached-signature` during capture to create a separate `.sig` file that can be checked without decryption.

To record the result of a boot or application check, add `--attest` when verifying. Slopack appends the signed statement to `app.slopack.att` beside the archive. To sign and check a new snapshot immediately, use the command below. It runs the sandbox without a separate prompt.

```sh
slopack snapshot --output ../app.slopack --sign --verify boot
```

## Restore or extract files

```sh
slopack restore ../app.slopack --target ../app-restored --start
```

Restore requires a new or empty directory and asks you to approve the plan. Use `--dry-run` to see it without applying it. If you change the archive, destination or startup options, review the new plan. Without `--target`, an archive named `app-20261216-120000.slopack` restores to `./app`.

Restore reads back project files, secret files and Docker volumes before startup. Missing, changed or unexpected entries stop startup. See `file_checks` in the JSON report. With `--start`, slopack starts the app after importing data and waits for health checks.

Compose uses the destination directory name unless the Compose file sets `name:`. Existing container names, volumes, networks and ports can [block a restore](compatibility.md#docker-compose). Stopping the original may free ports, but stopped containers still own their names. Use project-scoped resources, relative bind mounts and dynamic ports.

The snapshot report and `RESTORE.md` flag platform restrictions. Use `--require-portable` during capture to reject an archive that cannot be restored on every configured platform.

To read project notes such as `PROJECT.md`, `AGENTS.md` and `CLAUDE.md` without starting anything, use `extract`. Pass `--path` to select other project files. Extraction checks the archive and writes to a new or empty directory. It excludes secrets and data.

```sh
slopack extract ../app.slopack --target ../app-notes
```

For automation, add `--json` and check the [exit codes](error-codes.md). Without a terminal, restore requires `--approve PLAN_ID` from a matching `--dry-run --json`. The [agent skill](agent-skill/README.md) guides coding agents through the same approvals.

## Build and test

Use Go 1.27 or newer. The optional Docker tests use PostgreSQL, BusyBox, Redis, MySQL, MariaDB and WordPress. Recipe tests need mise, sqlite3, gpg and network access.

```sh
go build -o slopack ./cmd/slopack
go test -race ./...
SLOPACK_DOCKER_TESTS=1 go test ./...
SLOPACK_RECIPE_TESTS=1 go test ./cmd/slopack -run Recipe
```

See [Contributing](../CONTRIBUTING.md), [releases](releasing.md) and the [threat model](threat-model.md).
