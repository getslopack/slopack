# slopack

slopack is a local command-line tool that saves your code, Git history, database, uploads and `.env` in one encrypted `.slopack` file. You choose where to store it. No account, cloud service or telemetry.

## When to use slopack

- **[Prepare for a migration](#before-a-migration).** Take a checkpoint before you or a coding agent change the database. If the migration fails, restore a working copy alongside the broken one.
- **[Move to a new laptop](#restore-a-project).** Bring your local database, uploaded files and uncommitted changes with you.
- **[Archive a side project](#save-a-project).** Use `slopack snapshot --offline` to keep your Docker images even if they disappear from the registry.
- **[Test a backup](docs/cli.md#check-an-archive).** Run `slopack verify ../app.slopack --level boot` to see whether the app starts in a temporary sandbox.

> **Alpha.** Keep your existing backups while you test slopack with your project.

[Get started](#install) · [Agent skill](#use-the-agent-skill) · [Security](#security) · [CLI guide](docs/cli.md)

## Recovering from a failed migration

In this demo, a migration drops a PostgreSQL column and deletes Ada's avatar from a Docker volume. After `git restore`, the app passes its health check, but `GET /users/1` still returns **503**.

[![Terminal recording of a Docker Compose app restored from a checkpoint. The recovered API returns 200 with Ada's original avatar hash.](docs/media/compose-recovery.gif)](docs/media/compose-recovery.mp4)

slopack restores a copy saved just before the migration. The same request returns **200** there, and the avatar's SHA-256 hash matches the original. The broken app stays available for debugging.

[Download the 43-second recording](docs/media/compose-recovery.mp4?raw=true) · [Run the recovery test](tests/fixtures/compose-recovery/README.md)

## What gets saved

| In a Docker Compose project | What goes into the archive |
|---|---|
| Code | Git history, staged changes and working files, including untracked and ignored files that pass the [capture rules](docs/archive-format.md#file-trees) |
| Configuration | Compose files, active profiles and secrets such as `.env` |
| Databases | Logical dumps of supported PostgreSQL, MySQL and MariaDB services |
| Uploads and other files | Contents of local named Docker volumes |
| Docker images | Image digests by default. Add `--offline` to include the images themselves |

[Without Docker](docs/cli.md#projects-without-docker), slopack supports Node.js, Python, Go, Ruby and static sites. It records toolchain versions and run commands, can save SQLite databases and uses [mise](https://mise.jdx.dev) to restore the tools.

## Install

**macOS and Linux**

```sh
curl -fsSL https://get.slopack.dev/install.sh | sh
slopack version
```

If your shell can't find `slopack`, add `~/.local/bin` to your `PATH`.

**Windows** users can download and unpack the matching ZIP from [GitHub Releases](https://github.com/getslopack/slopack/releases). See [download verification](docs/cli.md#verify-a-download).

## Save a project

For Docker Compose, start your services first. In the project directory, preview what slopack will save and what it will skip.

```sh
slopack inspect
```

If the report says `partial`, review the warnings and back up any missing data separately. To create a **snapshot** in the parent directory and check its integrity, run both commands.

```sh
slopack snapshot --output ../app.slopack
slopack verify ../app.slopack
```

**Keep a separate copy of your key.** The first snapshot creates `~/.config/slopack/key.agekey` by default. Without it you can't open the archive.

Snapshots leave services running by default. If database rows and uploads must stay in sync, [pause writes during capture](docs/compatibility.md#quiesced-snapshots).

## Restore a project

From the same directory, restore your snapshot into a new folder and start the app.

```sh
slopack restore ../app.slopack --target ../app-restored --start
```

Review the plan and confirm. slopack checks the restored files and volumes before startup and leaves the original in place. Omit `--start` to start the app later.

On another machine, install slopack, use the path to your archive and add `--identity /path/to/key.agekey` to the restore command.

For a test run, [`slopack verify ../app.slopack --level boot`](docs/cli.md#check-an-archive) starts the app in a temporary Docker sandbox and cleans up afterwards.

## Before a migration

A [checkpoint](docs/cli.md#take-a-local-checkpoint) is a full snapshot saved in local project history. Use its ID to restore a copy, as in the demo. Checkpoints are experimental.

```sh
slopack checkpoint "before migration" --consistency quiesced
slopack history
```

The `--consistency quiesced` option temporarily stops Compose services that write data. Pause external writers separately. To restore, replace the example ID with the one printed by `checkpoint`.

```sh
slopack restore cp_012345abcdef --to ../recovered --start
```

## Use the agent skill

The [slopack skill](docs/agent-skill/README.md) lets a coding agent inspect your project, explain any gaps and test a restore. It uses the CLI directly and asks you to approve the restore plan.

After installing the CLI, copy the [`slopack` skill folder](docs/agent-skill/slopack) into `~/.agents/skills/` for Codex or Cursor, or `~/.claude/skills/` for Claude Code. Try this prompt in your project.

> Use slopack to back up this project before the migration. Check that the database and uploads are included, then test whether the app starts from the backup.

## Security

- **Protect the key.** slopack encrypts archives with [age](docs/archive-format.md#encryption). The default private key is unencrypted on disk. Run `slopack key` to find it and keep it out of Git.
- **Restore only projects you trust.** Even without `--start`, a restore can run database containers or install dependencies. Use plain `slopack verify` to check integrity without running the project.
- **Check the source of shared archives.** Anyone with your public key can encrypt a file for you. Use [SSH signatures](docs/cli.md#sign-an-archive) to verify who signed it.

Read the [threat model](docs/threat-model.md) or [report a vulnerability privately](SECURITY.md).

[Configuration](docs/config.md) · [Compatibility](docs/compatibility.md) · [Contributing](CONTRIBUTING.md) · [MIT license](LICENSE)
