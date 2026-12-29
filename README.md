# slopack

Git saves your code. slopack saves the whole project.

You know the drill: the code is in Git, but the database lives in a Docker volume, the uploads in another one, and the `.env` only on your laptop. slopack packs all of it into one encrypted file that you can unpack on another machine, and tells you honestly what made it into the box and what did not.

It is a small, local-first command-line tool and a hobby project. No accounts, no cloud, no telemetry.

> **Alpha.** It works, it is tested, and it may still change its mind about the archive format, flags, and reports between releases. Keep your old backups around for now.

## What it can do today

For a Docker Compose project, slopack can capture the following data.

- Project files, including untracked and Git-ignored assets that pass the [capture rules](docs/archive-format.md#file-trees), plus Git history and staged changes.
- Secret files such as `.env` and data in local named Docker volumes.
- Logical dumps of PostgreSQL databases with their roles, and MySQL and MariaDB application databases with supported grants. See the [WordPress examples](docs/config.md#mysql-and-mariadb).
- Project context from `PROJECT.md`, `AGENTS.md`, `CLAUDE.md`, specs and decision records. Use `extract` to read these or other project files without restoring the whole archive.

Run `inspect` to review coverage before capture. Use `--consistency quiesced` to stop Compose writers temporarily. Pause external writers separately to keep the database and files in sync.

Without Docker, for a Node.js, Python, Go, or Ruby app or a static site: your files and secrets as above, the toolchain versions and the exact install, build, and start commands, SQLite databases copied consistently while the app runs, and with `--offline` the dependencies too. A restore installs the same toolchains with [mise](https://mise.jdx.dev) and, with `--start`, starts the app. These commands run on your machine, not in a sandbox; see [docs/compatibility.md](docs/compatibility.md#stacks-without-docker).

New snapshots store an encrypted inventory with paths, sizes and SHA-256 hashes for regular files. `verify` checks the archived files against it. `restore` reads back the restored files and volumes before startup. Use `verify --level boot` to test startup in a temporary sandbox or `verify --level application` to run [your own checks](docs/config.md#mysql-and-mariadb) there.

If `inspect` identifies an unsupported database or an external connection, the snapshot stays `partial` even when the raw volume passes file verification. Keep a separate database backup. See [database detection](docs/compatibility.md#database-detection) and [rebuildable Redis caches](docs/config.md#unsupported-databases-and-redis-caches).

## Install

On macOS or Linux:

```bash
curl -fsSL https://get.slopack.dev/install.sh | sh
```

It downloads the latest release for your system from [GitHub Releases](https://github.com/getslopack/slopack/releases), checks its checksum, and puts `slopack` in `~/.local/bin`. To choose a version or installation directory, use one of these commands.

```bash
curl -fsSL https://get.slopack.dev/install.sh | sh -s -- v0.1.0-alpha.5
curl -fsSL https://get.slopack.dev/install.sh | SLOPACK_INSTALL_DIR=/usr/local/bin sh
```

On Windows, grab the `.zip` for your system from the releases page. Or build it yourself, see [Hacking on slopack](#hacking-on-slopack).

<details>
<summary>Checking a download by hand</summary>

`checksums.txt` is signed with [Sigstore](https://www.sigstore.dev/) by the release workflow, and every archive comes with build provenance and an SPDX SBOM. macOS binaries are signed and notarized.

```bash
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/getslopack/slopack/\.github/workflows/release\.yml@refs/tags/v'
sha256sum --ignore-missing -c checksums.txt
gh attestation verify slopack_0.1.0-alpha.5_linux_amd64.tar.gz --repo getslopack/slopack
```

</details>

You will also need [Docker with Compose](docs/compatibility.md#tested-environments) for a Compose project, or mise to restore one without Docker (and Docker to verify it, unless `--on-host`). slopack makes its own key, so you need no key tools. The first time slopack copies a volume, Docker pulls its small helper image; see [docs/compatibility.md](docs/compatibility.md#docker-volumes).

## Before a risky migration (experimental)

Git can put the code back, but not a dropped column or a deleted upload.
In a running Compose project, save a local checkpoint before an agent changes data:

```bash
slopack checkpoint "before auth migration" --consistency quiesced
slopack history
slopack show cp_012345abcdef
slopack restore cp_012345abcdef --to ../auth-recovered --start
```

Use the ID printed by `checkpoint`. `quiesced` temporarily stops Compose
writers; it cannot stop outside writers. Omit it for a live snapshot without
a cross-resource consistency guarantee. Check the resources and warnings
before proceeding. A checkpoint checks archive integrity, including the
per-file inventory. To test startup, run `slopack verify ARCHIVE --level boot`
with the archive path printed by `checkpoint`.
Restore still requires approval. It never rolls back in place.

These commands accept `--json` and `--project-dir DIR` (default: current
directory). `history` lists IDs, labels, timestamps, sizes, consistency
modes and capture statuses. `show` reads the saved report.
Labels appear in output, so don't put secrets in them.

Each checkpoint is a full encrypted `.slopack` archive and encrypted report
under `$XDG_STATE_HOME/slopack/checkpoints` (default `~/.local/state/slopack/checkpoints`).
History belongs to the physical directory path. If you moved or deleted the
project, pass `--project-dir /original/physical/path` to both `history` and
`restore`. The original directory need not exist. Use `--to` to choose the
destination and repeat the dry run if you change the checkpoint or destination.
Keep the state directory and your slopack key outside
the project. There is no automatic pruning. See the [recovery test](tests/fixtures/compose-recovery/README.md)
or [try the local pilot](docs/checkpoint-pilot.md).

Use `slopack pin ID` to keep a checkpoint and `slopack unpin ID` to release
it. `slopack prune --dry-run` lists eligible IDs and archive bytes without
deleting anything. `slopack prune --delete ID` permanently deletes **one**
eligible checkpoint. Both commands check archive integrity, file inventories,
the host platform and the restore plan without starting the app. A partial
capture, a legacy tree without an inventory, or an unsupported resource cannot
replace the last usable checkpoint. Only older, unpinned checkpoints are eligible.

**Upgrading from alpha.4 or earlier?** Update slopack on each restore machine
before creating new snapshots. Older clients cannot restore the new file trees.
Older archives still open with artifact-level checks and a
`verify.no_file_inventory` warning. Make a fresh snapshot for per-file checks.
Update every client that [prunes shared history](docs/compatibility.md#upgrading-to-010-alpha5) too.

### What gets checked

Slopack includes untracked and Git-ignored files unless a separate capture
rule excludes them. To block a snapshot if a critical file is missing or
excluded, list it in [`.slopack.yaml`](docs/config.md#fields).

```yaml
config_version: 2
project: demo
source:
  required: [src/main/java/Main.java, assets/logo.svg]
```

Requiring a directory alone allows it to be empty. If Git is unavailable
for an existing repository, or if the project contains a nested repository,
the checkpoint is `partial`. Back up the missing history and index separately.

`verify` checks each file against the encrypted inventory. An actual restore
also reads back the project files, secret files and Docker volumes before
starting the application. Look for `file_checks` in the JSON report. Missing,
changed or extra entries stop startup. The readback costs one additional
read of the restored data. For the relationship between files and database
rows, add application checks.

## A quick tour

**1. Look before you leap.** In the project's directory, `inspect` tells you whether the project can be packed, what the archive would hold, and what it would leave out, with the `.slopack.yaml` lines that fix a problem. It changes nothing, needs no key, and does not even need Docker running:

```bash
slopack inspect
```

**2. Pack it.** With the project's services running:

```bash
slopack snapshot
```

The archive goes beside the project, named after it and the time, such as `../app-20261216-120000.slopack`; `--output` puts it elsewhere. It is encrypted to your post-quantum [age](https://age-encryption.org) key, which the first snapshot creates in `~/.config/slopack/key.agekey`. **Keep a copy of that key somewhere safe**, such as a password manager: without it, nobody can open your archives, including you. On another machine, put it in the same place, or pass it with `--identity`. `slopack key` shows where it is, and its public key, which others pass to `--recipient` to make archives for you.

<details>
<summary>Other keys, or a passphrase</summary>

To encrypt to someone else, or to a key you keep yourself, pass their public key with `--recipient age1pq1...` or a file of them with `--recipients-file`, and open the archive with `--identity` and the private key. [age](https://github.com/FiloSottile/age) v1.3 or newer makes such keys:

```bash
age-keygen -pq -o ~/keys/app.agekey
age-keygen -y ~/keys/app.agekey > ~/keys/app.recipients
```

Or pass `--passphrase` to `snapshot`, `verify`, `restore`, and `extract`, and slopack asks for a passphrase on the terminal. It never reads one from arguments, the environment, or a pipe, so scripts and agents use keys.

</details>

**3. Check it.** `verify` decrypts the archive and checks its artifacts and file inventories.

```bash
slopack verify ../app-20261216-120000.slopack
```

Use `slopack snapshot --offline` during capture to include Docker images in the archive. This lets you restore images you built locally without a registry. The archive gets as big as the images. Without it, the manifest pins each image by its registry digest, and a restore names the exact image to pull. `--with-images` is the old name of `--offline` and works until 1.0.

To prove the archive boots, not just decrypts, verify it at the `boot` level. Like a restore, it shows its plan first:

```bash
slopack verify ../app-20261216-120000.slopack --level boot --dry-run
slopack verify ../app-20261216-120000.slopack --level boot --approve <plan_id>
```

It restores the archive into a temporary directory as a separate Compose project, loads the data, starts the services, and waits until they are healthy. The sandbox publishes no ports, so it runs next to the original project, and its networks have no way out unless you add `--allow-network`. Then it removes everything it created: containers, networks, volumes, and the directory. Images loaded from an archive taken with `--offline` stay in Docker. A project the sandbox cannot contain, such as one with privileged services, the Docker socket, or bind mounts outside the project, is refused before anything starts. A project without Docker is verified in a Docker container too, which reaches the network only to install; `--on-host` runs it on your machine instead, unisolated.

To prove the application works, not just starts, list checks under `checks` in `.slopack.yaml` before the snapshot: an HTTP request to a service, a command in a service, or an SQL query with its expected answer (see [docs/config.md](docs/config.md)). `verify --level application` runs them in the sandbox, and the plan lists them before you approve it.

Anyone who has your public age key can make an archive for you, so sign yours to show who made them. `--sign` uses the SSH key Git signs commits with, or pass `--sign-key ~/.ssh/id_ed25519.pub`; the private key stays in ssh-agent or on its hardware key. The receiver lists trusted keys in `~/.config/slopack/allowed_signers`, in Git's format, or trusts a GitHub user's keys:

```bash
slopack snapshot --output ../app.slopack --sign
slopack verify ../app.slopack --signer github:alice --require-signature
```

`verify` and `restore` report who signed the archive. A signature that does not match always stops them; `--require-signature` also refuses unsigned archives and unknown signers. `--detached-signature` also writes `app.slopack.sig`, which anyone can check without decrypting.

A check in the sandbox proves the archive ran once; an attestation keeps that proof. `verify --level boot --attest` (or `application`) signs a statement of what was checked, when, and with which result, and appends it to `app.slopack.att` beside the archive. `verify` lists the attestations an archive has collected, and who signed them. To check and attest an archive right after taking it, pass `--verify`; it runs the sandbox without asking, since it holds what you just captured:

```bash
slopack snapshot --output ../app.slopack --sign --verify boot
```

**4. Unpack it somewhere else.** Restore always goes into a new or empty directory, so it never overwrites anything: by default `./app` for `app-20261216-120000.slopack`, or the one `--target` names. It shows its plan and asks before it changes anything; `--dry-run` only shows the plan:

```bash
slopack restore app-20261216-120000.slopack
cd app && docker compose up --detach
```

Or add `--start`, and the restore brings the whole project up once the data is in, waits until its services are healthy, and leaves it running.

To read an archive without restoring it, `extract` checks it as `verify` does, then writes only the files that say what the project is for, or those you name with `--path`. It never writes secrets or data, and runs nothing:

```bash
slopack extract ../app.slopack --target ../app-notes
```

## Good to know

- The restored Compose project is named after the target directory, unless the compose file sets `name:`. slopack will not reuse a name Docker already knows, so give the copy a different directory name than the original.
- Restore checks [Compose conflicts](docs/compatibility.md) after writing files and before starting services. Stopping the original may free ports, but stopped containers still own their names. Prefer project-scoped volumes and networks, relative bind mounts and dynamic ports.
- An archive that can be restored only on some systems, because of `platforms` in the config or file names another system cannot hold, says so in the snapshot report and in `RESTORE.md`. Add `--require-portable` to make that an error instead.
- slopack keeps a lock and a small journal in `.slopack/` inside the project and never packs it. Add `.slopack/` to your `.gitignore`.
- To let a coding agent (Cursor, Claude Code, Codex) drive slopack, install the [Agent Skill](docs/agent-skill/README.md). It runs the CLI with `--json` and asks you before every step the CLI would ask about.
- A project with several compose files, such as one per environment, is snapshotted as it runs: slopack reads the files, env file, and profiles from the running stack. To take another one, pass `--compose-file`, `--env-file`, and `--profile` to `inspect` and `snapshot`, or name them in `.slopack.yaml`; see [docs/compatibility.md](docs/compatibility.md#which-compose-files).
- Most projects need no config at all: without one, slopack captures recognized PostgreSQL, MySQL and MariaDB servers in the compose file. When one does, it goes in `.slopack.yaml`; see [docs/config.md](docs/config.md).
- Every command prints a report, or JSON with `--json`, and exits with 0 (all good), 1 (failed), 2 (bad input), 3 (blocked, some restore files may already exist), or 4 (done, but something needs your attention). The codes are in [docs/error-codes.md](docs/error-codes.md).
- Using slopack from a coding agent? Without a terminal, a restore runs only with `--approve <plan_id>` from a `--dry-run --json`, so the agent approves exactly the plan it was shown.

## Hacking on slopack

You need Go 1.27 or newer.

```bash
go build -o slopack ./cmd/slopack
go test -race ./...
# Docker tests use postgres:17-alpine, busybox:1.37, redis:7-alpine,
# mysql:8.4, mariadb:10.11 and wordpress:php8.3-apache.
SLOPACK_DOCKER_TESTS=1 go test ./...
SLOPACK_RECIPE_TESTS=1 go test ./cmd/slopack -run Recipe   # Node.js and Python apps with SQLite; needs mise, sqlite3, gpg, and the network
```

The module is `github.com/getslopack/slopack`. How the pieces fit together is in [docs/](docs/), and how to send a change in [CONTRIBUTING.md](CONTRIBUTING.md). Releases are described in [docs/releasing.md](docs/releasing.md).

## Security

slopack handles secrets and talks to your Docker daemon, so we take that part seriously. If you find a vulnerability, please report it privately, as described in [SECURITY.md](SECURITY.md). What slopack does and does not protect against is in [docs/threat-model.md](docs/threat-model.md).

And please do not commit age keys, `.env` files, database dumps, or `.slopack` archives.

## License

[MIT](LICENSE).
