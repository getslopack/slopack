# Changelog

All notable changes to slopack are listed here. Versions follow [Semantic Versioning](https://semver.org/); until 1.0, and in alpha releases especially, the archive format, flags, and reports may change.

## Unreleased

## 0.1.0-alpha.5

### Added

- New snapshots include encrypted file inventories for project files, secret files and Docker volumes. `verify` checks each file tree against its inventory. Restore reads the files back before startup and stops on missing, changed or extra entries. The restore JSON report includes `file_checks`.
- Set `source.required` in a version 2 config to stop capture if a critical file is missing or excluded. Untracked and Git-ignored assets are included unless a separate capture rule excludes them.
- Save encrypted local checkpoints, browse history, pin a checkpoint and restore by ID to a fresh directory. Pruning protects pinned checkpoints and the last usable copy.
- Compose projects can capture and restore MySQL and MariaDB with logical dumps and supported account grants. WordPress recovery tests cover both engines, including the contents of a published post and the SHA-256 hash of an uploaded image.
- Slopack reports detected unsupported databases and unresolved external connections as manual actions. The result stays `partial` through verification and restore. Use `runtime.config.rebuildable_caches` for disposable Redis services.

### Changed

- Upgrade the CLI on every machine that restores new archives or prunes shared history. The archive format stays at version 2. File trees now use payload version 2. Older trees remain readable with artifact-level checks and a `verify.no_file_inventory` warning. Make a fresh snapshot for per-file verification.
- Automatic MySQL and MariaDB capture requires a running server, client tools and working credentials. Omitted servers, unsupported accounts and uncovered WordPress dependencies make the result `partial`.
- InnoDB dumps use a single transaction by default. MyISAM and Aria require explicit permission to take a global read lock.
- Restore approvals are bound to the snapshot and destination. Slopack checks for conflicting Compose resources before starting the restored project.

## 0.1.0-alpha.4

### Added

- A Compose project is snapshotted as it runs: slopack reads the compose files, env files, profiles, and project name from the labels of the running stack, so a project started with `-f compose.yaml -f compose.prod.yaml --env-file .env.prod --profile debug` needs no config. `--compose-file`, `--env-file`, and `--profile` on `inspect` and `snapshot`, and `runtime.config.env_files` and `profiles` in `.slopack.yaml`, choose another one; files other than the running stack's warn with `compose.stack_mismatch`. Env files are captured as secret files, and restore and verify run with the same files, env files, and profiles. When a plain `docker compose up` would run the restored project otherwise, `compose.start_command` gives the command that starts it.
- `inspect` names the compose files, env files, and profiles it takes, and where they came from.
- Without `resources` in `.slopack.yaml`, every PostgreSQL service of the compose file is captured as `database:<service>`, instead of the manual action `compose.undeclared_database`. The `user` of a `db.postgresql` resource is optional: by default it is `POSTGRES_USER` of the service, read in its container so that an `env_file` counts, or `postgres`. A snapshot of such a project now needs its database running.

### Fixed

- Without config, `compose.override.yaml` and its kin were left out, unlike `docker compose up`, and so was `COMPOSE_FILE`; services of a profile were never captured. Files of environments such as `docker-compose.prod.yml` without a default compose file are now `compose.ambiguous_files` instead of a project without Compose.

### Changed

- `runtime.compose` writes `payload_version` 3, which records profiles and env files. slopack 0.1.0-alpha.3 and older verify the integrity of such an archive, but refuse to restore it with `restore.unsupported_payload`; archives of older versions restore as before.

## 0.1.0-alpha.3

### Changed

- A project goes from `inspect` to `restore` with no flags. `snapshot` without a key encrypts to the user's key, `~/.config/slopack/key.agekey`, and creates it on the first snapshot with the `key.created` warning; `verify`, `restore`, and `extract` decrypt with it without `--identity`. Without `--output`, the archive goes beside the project, named after it and the time; without `--target`, `restore` writes into a directory named after the archive.
- `inspect` answers in its text output whether the project can be packed, what the archive would hold, and what is left to fix. Its JSON is unchanged.

### Added

- `slopack key` shows where the user's key is, and its public key to pass to `--recipient`, creating the key if it is missing.
- Reports name the archive a snapshot wrote in `archive`, and the command to run next in `next`, with the project's absolute path.

## 0.1.0-alpha.2

### Added

- `inspect` and `snapshot` list in `context_files` the files the snapshot keeps that say what the project is for: `PROJECT.md`, `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.github/copilot-instructions.md`, `.cursor/rules`, `.kiro/specs`, `openspec`, `specs`, `docs/adr`, and `docs/decisions`. `RESTORE.md` names them first, and `snapshot.no_context` warns when there are none.
- `slopack extract ARCHIVE --target DIR` checks an archive as `verify` does, then writes those files into a new directory without restoring anything else; `--path` chooses other files or directories of the project. Secrets and data are never extracted.
- The Agent Skill offers to write or update `PROJECT.md`, what the project is for, where it stands, and what comes next, before a snapshot.
- Projects without Docker: `runtime.recipe` recognizes a Node.js (npm, pnpm, yarn), Python (uv, poetry, pip), Go, or Ruby application, or a static site, by a recipe, records its toolchains and package manager with their versions and the commands it installs, builds, and starts with, and keeps the recipe in the archive. A restore installs the toolchains with mise and runs those commands; `--start` starts the application in the background and waits for its health check. Your own recipes go in `~/.config/slopack/recipes/` or `.slopack/recipes/`. A project without a compose file gets a recipe runtime without config.
- `snapshot --offline` puts the dependencies of npm, pnpm, Yarn, uv, Poetry, Go, and Bundler projects into the archive, and a restore installs them without the registry. Poetry then puts the virtual environment into the project, as `.venv`, and Yarn 2 and later, whose Plug'n'Play reads the packages from the cache, the cache, as `.yarn/cache`. Yarn 1, which has other flags, gets its own commands. The workspaces of npm, pnpm, Yarn, and uv are fetched whole, and for uv also the build backends of the project and its members.
- `db.sqlite` copies an SQLite database with the online backup while the application writes, and checks the copy. Undeclared database files in the project are reported with `sqlite.undeclared`.
- `verify --level boot` and `application` run recipe projects in a sandbox: a Docker container of a pinned image with mise, which reaches the network only to install, and builds, starts, and answers the checks on an internal network. Without Docker, verify stops with `recipe.sandbox_unavailable`; `verify --on-host` runs the project on this machine, in a temporary directory, and says so with `recipe.not_isolated`. `--attest` refuses `--on-host`.
- An archive taken with `--offline` whose dependencies may hold native code records the architecture they were fetched for, and a restore on another one stops with `recipe.other_platform` before it writes anything.
- Restore and verify plans list every command they will run, and the plan ID covers them.
- Commands slopack runs inherit `HTTPS_PROXY`, `HTTP_PROXY`, `ALL_PROXY`, and `NO_PROXY`, in upper or lower case, so package managers and mise work behind a proxy.

- `snapshot --passphrase` encrypts the archive to a passphrase instead of age keys, and `verify --passphrase` and `restore --passphrase` open it. The passphrase is asked twice on the terminal, without echo, and never read from arguments, the environment, or a pipe.
- `runtime.config.quiesce.keep` lists the services a quiesced snapshot leaves running; they are reported as possible writers.
- `compose.database_volume` says how the volume is copied: live, or from a server stopped by quiesce.
- `docs/agent-skill` holds an Agent Skill for Cursor, Claude Code, and Codex.
- `snapshot --offline` (also `--with-images` until 1.0) puts the image of every service into the archive with `docker save`, and a restore loads and names them without a registry. Every snapshot now records the services' images, and a restore checks them before it writes anything: a missing image or one for another platform blocks it, even in a dry run.

- A PostgreSQL resource captures every database of its server, not one: with `exclude` to leave some out, their extensions, and the roles with their attributes and memberships. Passwords are never stored: `passwords` names the variable of the service that holds each one, and a restore sets it as a SCRAM verifier. Several PostgreSQL services can be declared.
- Before a restore changes a PostgreSQL server, it checks that the server can take the snapshot as it is: the same major version, the same C library for databases that sort with it, the extensions, and the settings of databases that already exist. A difference blocks the restore with `postgresql.incompatible`.
- A data directory of a declared PostgreSQL service in a bind mount inside the project, such as `./pgdata`, is left out of the source, since the dump captures it.

- `snapshot --consistency quiesced` stops the project's services, except the declared databases, while the data is captured, and starts them again after, even if the snapshot fails. The manifest records how the data was captured, and what may still have written to it.
- Project files that change while a snapshot reads them are reported with `source.changed_while_read`.
- The manifest records the environment of runtimes (images with their digests), the engine of databases (such as PostgreSQL 17.2), and has room for the variables through which an application reaches its services.

### Changed

- `db.postgresql` is at `payload_version` 2, and `config.database` is now optional: it names the database slopack connects to. Archives of 0.1.0-alpha.1 still restore.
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
