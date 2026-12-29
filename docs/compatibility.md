# Compatibility

**Status:** draft. What slopack works with, what it does not, and why. It grew out of the Compose and PostgreSQL spikes, and only what CI tests counts as supported.

## Tested environments

| Component | Version | Notes |
|---|---|---|
| Docker Desktop (macOS, linux/arm64 engine) | 29.4.1 | Spike only, not CI. |
| Docker Compose | v5.1.3 | Built on compose-go v2.10.2. |
| PostgreSQL (official images) | 17.12, 18.7, 19.0 on Alpine; 17.12 on Debian | Spike only, not CI. |
| WordPress with the official database images | `wordpress:php8.3-apache`, `mysql:8.4`, `mariadb:10.11` | Docker recovery tests in CI. |
| age file format | v1, post-quantum recipients | Reading needs age 1.3 or later outside slopack. |
| Git | 2.54 on macOS; the versions of the GitHub Actions runners in CI | Restore needs Git 2.29 or later for `git init --object-format`. |
| mise | 2026.12.9 in CI; 2025.2.6 by hand on macOS arm64 | Stacks without Docker. |
| Node.js, npm | 25.9.0, 11.12 | The Next.js fixture, Next.js 16.5. |
| Yarn | 1.22.22, 4.19.0 | The Express fixtures; Yarn 4 with Plug'n'Play. |
| Python, uv, Poetry | 3.12.16, 0.13.15, 2.5.3 | The FastAPI fixtures. |
| SQLite shell (`sqlite3`) | 3.51.0 | Snapshots of `db.sqlite` only. |

Docker Compose v2 is not tested. The current Compose line is v5.

## Operating systems

slopack is built for Linux, macOS, and Windows on amd64 and arm64. CI runs every test that does not need Docker on `ubuntu-latest`, `macos-latest`, and `windows-latest`. The tests of stacks without Docker (`SLOPACK_RECIPE_TESTS=1`) run on `ubuntu-latest` (amd64) and `macos-latest` (arm64), with mise and the tools the fixtures pin. Linux CI runs selected Docker tests (`SLOPACK_DOCKER_TESTS=1`) for PostgreSQL migration recovery, unsupported databases and WordPress with MySQL and MariaDB.

| | Linux | macOS | Windows |
|---|---|---|---|
| Unit and adapter tests | CI | CI | CI |
| Snapshot and restore against Docker | CI for migration, Redis and WordPress recovery | by hand (Docker Desktop) | not verified |
| Stacks without Docker (`SLOPACK_RECIPE_TESTS=1`) | CI | CI | not verified |
| Permission bits | kept | kept | derived; see [archive-format.md](archive-format.md#file-trees) |
| Private files (staging, journal, secrets) | mode 0600 and 0700 | mode 0600 and 0700 | access list for the user and the system |

An archive moves between systems unless it holds `restore_platforms`: from `platforms` in `.slopack.yaml`, or from file names some systems cannot create. Restore elsewhere stops before it writes anything; `snapshot --require-portable` refuses to write such an archive. The rules are in [archive-format.md](archive-format.md#restore-platforms).

| Archive from | to Linux | to macOS | to Windows |
|---|---|---|---|
| Linux | yes | unless names differ only in case | unless names differ only in case, or Windows does not allow them |
| macOS | yes | yes | unless Windows does not allow the names |
| Windows | yes, with executable bits only for files Git tracks as executable (`snapshot.modes_derived`) | the same | yes |

## Format versions

slopack versions four formats separately. Each version is a whole number starting at 1. The version of the slopack binary never stands in for any of them.

| Version | Covers | Where it is stored |
|---|---|---|
| `format_version` | The archive: encryption, compression, tar layout, and the manifest schema outside `adapter_metadata`. | `manifest.yaml` |
| `payload_version` | One adapter's artifacts and its `adapter_metadata`. Each adapter counts its own. | The resource entry in `manifest.yaml` |
| `config_version` | `.slopack.yaml`. | `.slopack.yaml` |
| `schema_version` | JSON reports. | Every JSON report |

The first release, 0.1.0-alpha.1, froze version 1 of each format. Archives are at `format_version` 2 since it added `manual_actions`. The strict project configuration is now at `config_version: 2`. Version 1 remains readable with its original keys. To use `source.required`, change the version to 2.

### Upgrading to 0.1.0-alpha.5

New snapshots use `payload_version: 2` for `source.filesystem`, `secrets.files` and `storage.docker-volume`. The outer `format_version` stays at 2. Upgrade the restoring CLI before creating new archives. Alpha.4 and earlier cannot restore these file trees.

Alpha.5 still reads version 1 trees. It checks the archive artifacts and reports `verify.no_file_inventory`. A fresh snapshot creates [per-file inventories](archive-format.md#file-inventories). The new checks cannot establish whether a file was already missing from the source at capture time. List critical worktree files in [`source.required`](config.md#fields) to catch that case.

Upgrade every client that prunes shared history before writing checkpoints with version 2 file trees. Earlier development builds with `prune` may delete the last readable checkpoint after checking the integrity of a newer archive they cannot restore. The current `prune` checks the restore platform, adapter availability, payload versions and inventories before selecting a retained checkpoint. It does not start services or check external runtime prerequisites.

### Reading

- Every slopack release reads every `format_version` and `config_version` that any earlier release wrote. Dropping one needs a new major version of slopack and a note in the changelog.
- An adapter reads every payload version up to the one it writes, its `PayloadVersion`, and keeps reading every version it ever wrote.
- slopack always writes the newest versions.
- An older format is converted in memory. The archive and `.slopack.yaml` are never rewritten.

### Unknown versions

| What is unknown | Result |
|---|---|
| `format_version` | The whole archive is read and authenticated first, because the manifest follows every artifact. Then slopack stops without publishing anything and names the slopack version it needs. |
| An adapter, or its `payload_version`, on a required resource | Integrity (L1) is checked. Restore and higher levels are blocked with `registry.adapter_not_found` or `restore.unsupported_payload`, before anything is written. |
| The same on an optional resource | The resource is skipped and reported as `not_verified`. The result is `partial` if the resource is part of what was asked for. |
| `config_version` | `config.invalid`. Nothing runs. |

### What is a breaking change

The manifest and `.slopack.yaml` are parsed strictly, and unknown fields are rejected. So for them, any change to the schema needs a new version, even adding an optional field. Otherwise an older reader would reject a valid file instead of naming the version it needs. This covers:

- adding, removing, or renaming a field;
- changing a field's meaning, type, units, or allowed values;
- a new entry type, naming rule, or limit in the tar layer;
- a new encryption or compression method.

Each of these bumps the version of the format it changes. A change inside one adapter's artifacts or `adapter_metadata` bumps only that adapter's `payload_version`. Adding an adapter changes no version.

JSON reports are the exception: they are read by other programs, which must ignore fields they do not know. Adding a field to a report is compatible. Removing or renaming a field, or changing its meaning, bumps `schema_version`. Adding an error code is also compatible; the rules are in [error-codes.md](error-codes.md).

### Tests

`internal/manifest/testdata/format-<N>.yaml` holds a manifest of each `format_version`. Every release must parse all of them, and the current version's file must encode back to the same bytes, so its schema cannot change unnoticed. A new format version adds a file; no file is removed. Restores of an unknown adapter or a newer `payload_version` are tested in `internal/application`.

## Docker Compose

### How slopack talks to Compose

slopack runs the `docker compose` CLI of the host, with each argument passed separately and no shell. It does not parse compose files with its own copy of `compose-go`.

The reason is that the CLI defines what actually runs. Compose v5.1.3 is built on compose-go v2.10.2, while the current Compose (v5.8.1) uses v2.17.0 and the latest library is v2.18.0. A parser built into slopack would interpret files by its own version, not the user's, and could snapshot a different stack from the one that runs.

| Need | Command |
|---|---|
| Effective configuration | `docker compose -f … --env-file … --profile … -p … config --format json` |
| Report without secrets | the same with `--no-interpolate --no-env-resolution` |
| Required variables | `config --variables` |
| Running containers | `ps --format json` (one JSON object per line) and `docker inspect` |
| Running stack differs from the files | `up -d --dry-run --no-build --pull never` |

The effective configuration contains secrets. Interpolated values and `env_file` contents are inlined, for example a database URL with its password. slopack treats it as a secret: it never logs or prints it and stores it only inside the encrypted archive. The output without interpolation keeps `env_file` paths and `${VAR}` references, so `inspect` uses it for reports. It cannot be used for security checks, because a mount source like `${DATA_DIR}` stays unresolved there.

Matching the running stack to the files uses container labels: `com.docker.compose.project`, `project.config_files`, `project.working_dir`, and the image ID of each container. To detect drift, slopack runs `up --dry-run` and looks for `Recreate`. The spike confirmed that this does not touch containers.

`config --hash` cannot be used for drift. In v5.1.3 it differs from the container's `config-hash` label for every service with `env_file`, even when Compose itself considers the container up to date.

### Which compose files

A project often has several compose files, such as `compose.yaml` with `compose.dev.yaml`, `compose.stage.yaml`, and `compose.prod.yaml`, and starts one environment with `-f`, `--env-file`, and `--profile`, or with `COMPOSE_FILE` in `.env`. slopack takes the stack that actually runs. It chooses the compose files, env files, profiles, and project name, in this order:

1. `--compose-file`, `--env-file`, and `--profile` given to `inspect` and `snapshot`, relative to the project. Each may be repeated, in Compose's order.
2. `runtime.config.files`, `env_files`, and `profiles` in `.slopack.yaml`.
3. The stack that runs from the project directory, by the labels Compose gives its containers: `com.docker.compose.project.config_files` and `environment_file` name the files it was started with, and the profiles are those that enable the services that run. A stack started with `-p` is found by its name.
4. What `docker compose up` would read: `COMPOSE_FILE` and `COMPOSE_PROFILES` from slopack's environment or the env file, then the default compose file with its override, the first of `compose.override.yml`, `compose.override.yaml`, `docker-compose.override.yml`, and `docker-compose.override.yaml`. Compose reads the rest of the env file, such as `COMPOSE_PROJECT_NAME`, itself.

What the first two name wins, and the rest still comes from the running stack when it runs with the same files. Chosen files that are not those of the running stack only warn, with `compose.stack_mismatch`, since a snapshot of a stopped environment next to a running one is normal; the data then comes from whatever the services of the chosen files reach. The report and `inspect` name the files, env files, and profiles taken, and where they came from.

slopack never chooses between environments: more than one default compose file, files of environments such as `docker-compose.prod.yml` and no default file, or several running stacks of the project are the blocker `compose.ambiguous_files`, which lists the flags for each choice. A compose or env file outside the project is the blocker `compose.outside_project`. Env files are captured as secret files, like `.env`.

### Quiesced snapshots

`snapshot --consistency quiesced` stops the project's writers while the data is captured. The runtime is captured first, its configuration and images, while everything runs. Then slopack lists the running services with `ps --status running --services` and runs `docker compose stop` on all of them except the declared PostgreSQL, MySQL and MariaDB services, which the dumps read through, and the services listed in `runtime.config.quiesce.keep`, such as a proxy that writes nothing. A name in `keep` that is not a service of the project fails the snapshot before anything stops. It captures the databases, volumes, files, and secrets, then runs `docker compose start` on the same services, which starts their containers as they were, without creating them again. Services that were not running stay stopped.

The services are started again even if the capture fails or is canceled. If slopack itself is killed in between, the journal keeps what it stopped, and the next `inspect` or snapshot says so. A failed start leaves the snapshot `partial`, with `snapshot.resume_failed`.

A quiesced snapshot is consistent across databases, volumes, and files only if nothing else writes during the interval, which slopack cannot prove. It warns with `snapshot.unknown_writers` about what it knows can still write, a database service that publishes ports to the host and every service in `keep`, and records it in the manifest. Processes on the host can still change project files; such changes are reported with `source.changed_while_read`.

`include` and `extends` are already resolved in `config` output, so the files they reference are not listed anywhere. slopack finds them by reading the `include` and `extends.file` keys of the source compose files, recursively. Every referenced file must be inside the project root.

### Supported subset

slopack checks the effective configuration from `config --no-env-resolution --format json` when it discovers the project, so a dry run reports the same as a snapshot. That output has variables resolved, so mount sources are real paths, and keeps `env_file` paths. It holds interpolated values, so it stays in memory; findings name services, keys, volumes, networks and paths, never values. `include` and `extends` are resolved in that output, so slopack reads them from the compose files, recursively.

Keys are checked against an allowlist; a key that is not listed is unsupported until it is tested.

**Supported:** `annotations`, `attach`, `build`, `cap_drop`, `command`, `configs`, `container_name`, `cpu_shares`, `cpus`, `depends_on`, `deploy` (`endpoint_mode`, `labels`, `mode`, `placement`, `replicas`, `resources`, `restart_policy`, `rollback_config`, `update_config`), `develop`, `dns`, `dns_opt`, `dns_search`, `domainname`, `entrypoint`, `env_file`, `environment`, `expose`, `extra_hosts`, `group_add`, `healthcheck`, `hostname`, `image`, `init`, `labels`, `links`, `logging`, `mem_limit`, `mem_reservation`, `memswap_limit`, `networks`, `pids_limit`, `platform`, `ports`, `post_start`, `pre_stop`, `profiles`, `pull_policy`, `read_only`, `restart`, `scale`, `secrets`, `shm_size`, `stdin_open`, `stop_grace_period`, `stop_signal`, `tmpfs`, `tty`, `ulimits`, `user`, `volumes`, `volumes_from`, `working_dir`, and `x-` extensions. At the top level: `name`, `services`, `networks`, `volumes`, `secrets`, `configs`, and `x-` extensions. `network_mode: service:…` shares a network namespace inside the project and is supported; `security_opt: no-new-privileges` only restricts the service.

**Volumes:** named volumes with the `local` driver and no driver options, anonymous volumes, `tmpfs` and `image` mounts, and bind mounts whose source is inside the project root. Named volumes are copied, see [Docker volumes](#docker-volumes); anonymous volumes start empty after a restore, as Compose creates them.

**Not captured** (`compose.not_captured`): what lives outside the project is not in the archive. Each finding is a manual action, and the snapshot is partial (exit 4):

- bind mounts, `env_file`, build contexts, and secret or config files outside the project root;
- files that `include` or `extends` name outside the project root, or with variables or URLs slopack cannot check;
- external volumes, networks, secrets and configs;
- volumes with a driver other than `local`, or with driver options, such as NFS.

**Undeclared database** (`compose.undeclared_database`) applies to [MySQL and MariaDB](#mysql-and-mariadb) and to PostgreSQL. Slopack recognizes a service that runs the PostgreSQL server of the `postgres` or `postgis/postgis` image, from any registry and at any tag, with no `db.postgresql` resource for it. The server runs if the service overrides no `entrypoint` and has no `command`, or a `command` that starts with `postgres` or with a flag. A service of that image that runs `psql` or a shell is a client and is not reported. Without `resources` in `.slopack.yaml`, or without the file, every such service is declared: `database:<service>`, required, captured as the user the image was set up with, `POSTGRES_USER` of the service's environment or `postgres`. Once `.slopack.yaml` declares resources, it says what is captured: a service it leaves out is not in the archive, so it is a manual action with the resource to add, and the snapshot is partial.

**Unsafe to run** (`compose.unsafe`): settings that give a service power over the host. The snapshot keeps them and warns, so you know what a restored copy will be allowed to do:

- `privileged`, `cap_add`, `security_opt` other than `no-new-privileges`, `devices`, `device_cgroup_rules`, `gpus`, device reservations under `deploy.resources`;
- `network_mode`, `pid`, `ipc`, `uts`, `cgroup` or `userns_mode` set to `host`, or to `container:…`; `volumes_from: container:…`; `external_links`;
- a `runtime` other than `runc`, and `use_api_socket`;
- the Docker socket (`docker.sock`, `podman.sock`, `containerd.sock`) as a bind mount, and named pipes.

**Unsupported** (`compose.unsupported_key`): any other key blocks the snapshot, for example `sysctls`, `cgroup_parent`, `label_file`, or `mac_address`, as do volume mounts of other types. The blocker lists up to 10 of them.

**Restore conflicts:** after writing the target files, before starting even the database, restore checks the resolved Compose configuration. A different project name does not isolate explicit names: existing container names (including stopped containers), volume names and network names block restore. External volumes and networks, non-local volumes, volume driver options and bind mounts outside the target also block it (`compose.resource_conflict`). Use project-relative bind sources and project-scoped resources.

Fixed published TCP and UDP ports are probed on the local host for all services. Docker chooses dynamic ports and ports from ranges. A probe does not reserve a port, see a remote daemon's listeners or guarantee that Docker can publish it. Restore does not rewrite `container_name`, ports, credentials or application URLs. It is not a sandbox. A dry run alone does not perform these runtime checks.

`restore --start` runs `docker compose up --detach --no-build --pull never` on the whole project once the data is imported. For single-container services with explicit health checks and only required `service_healthy` dependencies, Slopack reads `docker compose ps --all --format json` until every expected container is running and healthy. It also does this when starting a single database without dependencies. It waits 100 ms between queries for the first two seconds, then 500 ms. Docker runs the original checks at their configured intervals. Missing, duplicate, exited or unhealthy containers fail the restore.

Other configurations, including profiles, scaling, deploy settings and services without explicit checks, use Compose's native `--wait`, as does sandbox verification. On failure Slopack stops the restored services and keeps their data. The report lists the application startup result as `start runtime:main`.

### Images

Every snapshot records the image of each service: the image its container ran, running or stopped, or else the image its name stands for on the machine. A snapshot with `--offline` also saves each image with `docker save`, so that a restore needs no registry; slopack never pulls or builds. See [archive-format.md](archive-format.md#docker-compose) for what is stored and how a restore puts images back.

A snapshot without images warns (`compose.image_unpinned`) about an image that is not on the machine, or that was built or loaded there and is in no registry: a restore on another machine will miss it. A snapshot with images is blocked instead (`compose.image_missing`) if an image is not on the machine.

Limits:

- An image is restored only on an engine of its platform, such as `linux/arm64`; slopack does not emulate (`compose.image_platform`).
- An image pinned by digest (`image: name@sha256:…`) must be pulled even from a snapshot with images: `docker load` does not give an image its digest name back.
- A restore of named volumes still needs the helper image; Docker pulls it the first time, see [Helper image](#helper-image).
- The tests use the classic image store of Docker Engine. With the containerd image store, an image ID is the digest of its manifest rather than of its configuration; this is not tested yet.

## Docker volumes

Each local named volume with no driver options becomes a `storage:<volume>` resource of `storage.docker-volume`, depending on `runtime:main`. For a declared PostgreSQL, MySQL or MariaDB service, Slopack identifies the data directory by its mount target. The logical dump covers that directory. Other volumes on the same service, such as `/imports`, are copied and checked before the service starts. A volume used for both database data and other files is left to the dump. Slopack reports the uncovered files as `compose.not_captured` and marks the snapshot partial. A recognized database service without a declared resource produces `compose.undeclared_database`. A raw copy of its volume (`compose.database_volume`) may be inconsistent during a live snapshot.

### Helper image

slopack reads and writes a volume through a container of its helper image, `ghcr.io/getslopack/helper`, pinned by digest in `internal/adapters/storage/dockervolume`. The image holds one static binary, built from `cmd/slopack-helper` for `linux/amd64` and `linux/arm64`; it has no shell and no other files. `go run ./tools/helperimage -out DIR -check` rebuilds it from source as an OCI layout with the same digest: the build uses a fixed Go toolchain, no build IDs or VCS stamps, and fixed file times and owners. CI checks that the pinned digest still matches the source. The image is published only from the main repository, by `.github/workflows/helper.yml`, which fails unless the registry serves the pinned digest.

Docker pulls the image the first time a volume is copied; after that, snapshot and restore work offline. The container runs with no network, a read-only root filesystem, `no-new-privileges`, and all capabilities dropped except those it needs. Capture mounts the volume read-only, with `DAC_READ_SEARCH` to read every file. Restore adds `CHOWN`, `DAC_OVERRIDE` and `FOWNER` to set owners and modes. Its output is the volume's data, so its logging driver is `none`.

### Limits

- **Live copy.** The helper lists paths before copying and checks the second traversal against that list. A detected rename, disappearance or incomplete stream stops capture. This cannot guarantee a point-in-time view. Writes after a file was read and changes between separate resources can go undetected. A file that changes while it is read is reported with `volume.changed_while_read` and makes the snapshot partial; files that change one after another are not checked against each other. Take the snapshot with `--consistency quiesced`, or stop the services that write to the volume, for a consistent copy.
- **Missing volumes.** A volume Docker has not created yet, because the project never started, blocks the snapshot with `volume.missing`.
- **What is kept.** Directories, regular files, symbolic and hard links, numeric owners, modes and modification times. Pipes, sockets and devices are dropped, setuid and setgid bits are cleared, and extended attributes and ACLs are not kept; see [archive-format.md](archive-format.md#docker-volumes).
- **Restore.** The restore creates each volume, with the labels Compose expects, before the project starts, so Compose adopts it. It writes only into a volume it created. For payload version 2 it mounts the result read-only and compares the files and links to the encrypted inventory.
- **Windows.** Copying volumes through Docker Desktop on Windows is not verified yet.

## Stacks without Docker

A project without a compose file is recognized by a recipe: a YAML file that says which files mark the stack, where its toolchain versions are pinned, which package manager its lock file names, and how it installs, builds, starts, and answers. The snapshot records the toolchains and the package manager with their versions in the runtime's `environment`, and the commands it chose, with the recipe itself; a restore runs those, not the recipes of the slopack that restores.

| Recipe | Recognized by | Toolchain pinned by | Package managers | `--offline` | Start |
|---|---|---|---|---|---|
| `node` | `package.json`, without `deno.json` | `.nvmrc`, `.node-version`, `.tool-versions`, `mise.toml`, `engines.node` | pnpm, yarn, npm | npm cache, pnpm store, Yarn cache | `scripts.start`, with `PORT` |
| `python` | `pyproject.toml` or `requirements.txt` | `.python-version`, `.tool-versions`, `mise.toml`, `requires-python` | uv, poetry, pip (through uv) | uv cache, Poetry cache | none: give `start` in the config |
| `go` | `go.mod` | `toolchain` and `go` in `go.mod`, `.go-version`, `.tool-versions`, `mise.toml` | Go modules | the module cache, vendored at restore | `go run .` if `main.go`, with `PORT` |
| `ruby` | `Gemfile` | `.ruby-version`, `.tool-versions`, `mise.toml`, `ruby` in the `Gemfile` | Bundler, into `vendor/bundle` | `bundle cache` | `rackup` if `config.ru` |
| `static` | `index.html`, without the files of the stacks above | none | none | nothing to fetch | none: the files are served by whoever hosts them |

Your own recipes go in `~/.config/slopack/recipes/` (or `$XDG_CONFIG_HOME/slopack/recipes/`) and a project's in `.slopack/recipes/`; one with the id of a built-in recipe replaces it. Several recipes that recognize one project, such as `package.json` next to `pyproject.toml`, block the snapshot with `recipe.ambiguous` until the config names one. A project with a compose file is a Compose project: a recipe runtime next to it must be declared.

- **Versions.** A version that names one release, such as `20.11.1`, is recorded as it is. A line, such as `20`, or a range, such as `>=3.11`, records the version that runs on the machine if it fits, with `recipe.unpinned_version`. A package manager that is not part of a toolchain, such as pnpm or uv, takes its version from `packageManager`, `mise.toml`, or `.tool-versions`, or else from the machine.
- **Restore.** [mise](https://mise.jdx.dev) installs the recorded toolchains, and every command runs through `mise exec` with them, in the restored directory. The project's own `mise.toml` is not trusted, so mise ignores it. Without mise a restore stops with `recipe.mise_missing` before it writes anything. Commands are argument lists, never shell lines, and the plan lists every one before it is approved.
- **`--offline`.** The dependencies are fetched in a scratch copy of the lock files and manifests, never in the project, and stored in the archive; a restore installs from them without the registry. The copy holds every `package.json` outside `node_modules`, so the workspaces of npm, pnpm, and Yarn are fetched whole. For uv it holds the whole project, without dependencies and caches, and the fetch installs it, so that the cache also holds the build backends that a restore needs for the project and its workspace members; uv looks them up by index, so a restore whose uv is set to another index than the snapshot's does not find them. With mise on the snapshot's machine, the fetch runs with the recorded toolchains, so packages with native code match them. Such archives restore only on the system and architecture they were made on, such as `darwin/arm64`, because native packages are fetched for one platform: anywhere else, the restore stops with `recipe.other_platform` before it writes anything.
- **Yarn.** Yarn 1 and Yarn 2 and later install with other flags, and the snapshot picks them by the version it records; a Yarn it cannot tell is taken to be 2 or later. Yarn 2 and later keep reading the packages from their cache with Plug'n'Play, so an archive taken with `--offline` puts them into the project's `.yarn/cache`, where they stay, as with zero-installs; files already there are kept. mise checks the signature of Yarn 1 with `gpg`, so restoring a Yarn 1 project needs it.
- **Start and verify.** `restore --start` starts the application in the background, in a process group of its own, with its output in `.slopack/logs/` and its process ID in `.slopack/run/` of the target, and waits up to two minutes for its health check: any HTTP answer below 500 on the health path, or a command that exits with 0. `verify --level boot` does the same in a temporary directory, in a sandbox: one Docker container of a pinned image with mise and the compilers native packages need, as your UID, with no capabilities, no published ports, and at most 1024 processes. The container reaches the network for `mise install` and, without `--offline`, the install commands; it builds, starts, and answers the checks on an internal network with no way out, unless you add `--allow-network`. It is removed with everything in it after the checks, even if one fails. The sandbox runs Linux, so it proves the project on Linux, and an `--offline` archive taken on macOS is refused with `recipe.other_platform`. Without Docker, verify stops with `recipe.sandbox_unavailable`; `--on-host` runs the commands on this machine instead, as your user, with the network, and the report says so with `recipe.not_isolated`. Use it only for archives you trust.
- **Not covered.** Services a recipe application needs besides SQLite, such as PostgreSQL next to a Node.js application, and the variables that point it at them, come with stage 3. Windows is not verified.

## SQLite

A `db.sqlite` resource is a database file of the project. The snapshot copies it with the shell's `.backup`, SQLite's online backup, which reads one consistent state even while the application writes, opens it read-only, and checks the copy with `PRAGMA integrity_check` before it enters the archive. The file and its `-wal`, `-shm`, and `-journal` companions are left out of the source. A restore writes the file back; it needs no SQLite. A database file nobody declared, found by its header in a `.db`, `.sqlite`, `.sqlite3`, or `.db3` file outside dependency directories, is reported as partial with `sqlite.undeclared` and the fragment that declares it: until then the source copies it as a file. `sql` checks run with `sqlite3` on a read-only connection.

## Database detection

Slopack looks for data that the archive cannot reliably restore. It reports the service, database family and relevant volume IDs where available. A `partial` result follows the archive through verification and restore, even when every captured file matches its inventory and the application boots. A partial checkpoint cannot replace the last complete one during pruning.

- **Compose images.** The detector matches image names across registries, tags and digests. It recognizes common MongoDB, Redis, Valkey, ClickHouse, Elasticsearch, OpenSearch, SQL Server, Cassandra, CouchDB, Neo4j and other server images. It skips recognized client jobs. These detections produce `compose.unsupported_database` and leave normal volume copying in place. Stopping writers with `--consistency quiesced` does not establish database recoverability.
- **Custom images.** Distinctive mount targets such as `/data/db`, `/var/opt/mssql` and `/var/lib/clickhouse` can indicate a database even when the image is unknown. A generic path like `/data` alone is insufficient. A custom layout may escape detection or require manual verification.
- **Connections.** Slopack inspects the active Compose service environment, including values supplied by `env_file`. It checks `DATABASE_URL`, `DB_URL`, `MONGODB_URI`, `MONGODB_URL`, `MONGO_URI`, `MONGO_URL`, `REDIS_URL`, `REDIS_URI`, `VALKEY_URL`, `POSTGRES_URL`, `POSTGRESQL_URL`, `MYSQL_URL`, `MARIADB_URL`, `CLICKHOUSE_URL`, `ELASTICSEARCH_URL` and `OPENSEARCH_URL`. A matching local service needs a compatible database family and an unambiguous service name or alias on a shared network. Unresolved settings, multi-host URLs and addresses overridden by `extra_hosts` produce `compose.external_database`. Local SQLite file URLs follow the existing file checks.
- **Projects without Compose.** The same connection keys in captured `.env`, `.env.*` and `*.env` secret files produce `secrets.external_database`. Slopack reads simple assignment lines, including `export` and quoted values. It does not evaluate shell code, inspect arbitrary application configuration or query remote databases.
- **Privacy.** Connection warnings name the variable, never its value. Credentials and connection details can still be present in encrypted project files and the sensitive Compose configuration. Slopack does not print the diagnostics of a failed `docker compose config` command because they may repeat those values.

Detection is heuristic. Review `inspect` alongside the services your application uses. Back up uncovered stores independently. Only [explicitly declared rebuildable Redis caches](config.md#unsupported-databases-and-redis-caches) are exempt from the Redis warning that makes a backup partial.

## MySQL and MariaDB

The Compose adapters use the tools in the running server container. The supported test matrix pairs WordPress with MySQL 8.4 or MariaDB 10.11. Restore to the same engine and major.minor series with the same `lower_case_table_names` setting. Use the same image where possible. Cross-engine migration, replication state, external tablespaces and remote database servers are outside this scope.

- **Discovery.** Without declared resources, Compose services using `mysql`, `mysql-server` or `mariadb` images become required `database:<service>` resources. Slopack ignores known client commands and asks for explicit configuration for ambiguous wrappers. If you declare any resources, list all database services. Omitted servers make the archive partial even when their raw volume is available.
- **Data files.** The server must report the expected `@@datadir`, normally `/var/lib/mysql`. A Compose command can set an absolute `--datadir`. Dedicated data mounts are excluded from file copying. Overlapping and shared mounts may contain unrelated files and produce a manual action. Other local named volumes are restored before starting the server.
- **WordPress.** Slopack matches `WORDPRESS_DB_HOST` to a Compose service name, allowing a port. A missing match or no captured mount covering the standard uploads path makes the result partial. Service aliases and host names supplied by a secret file may require manual verification. An explicitly named `WORDPRESS_DB_NAME` must exist on the matched server. Custom `wp-config.php`, storage plugins and excluded paths need application-specific checks.
- **Consistency.** Slopack uses `mysqldump` or `mariadb-dump` with `--single-transaction` for InnoDB. A global read lock is opt-in. Volatile, remote and unsupported table types stop capture. Pause schema, privilege and scheduled changes throughout capture. Object and grant comparisons detect some concurrent changes, but cannot prove a common point in time for a database and its uploads. Stop external writers and use `--consistency quiesced` for that purpose.
- **Access.** Set `MYSQL_ROOT_PASSWORD` or `MARIADB_ROOT_PASSWORD` in the server container. The adapters also read `_FILE` variants. The local root login, Unix socket and image client tools must work. The server must finish bootstrap and have networking enabled. Keep credentials available on restore through project secrets or the deployment environment.
- **Accounts.** The image user (`MYSQL_USER` or `MARIADB_USER`) uses its corresponding password variable. For additional users set `passwords` in the [resource config](config.md#mysql-and-mariadb). Slopack tests each mapped login. It supports simple `%` and `localhost` accounts using the engine's default authentication and database or table grants. The image manages root and internal accounts. Unsupported roles, authentication, host patterns, account restrictions or privileges and missing mappings produce `mysql.account_skipped` and a partial archive. Stale credentials stop capture or import.
- **Restore.** Use a fresh project. The image may initialize empty databases and matching accounts. Existing application objects, unrelated accounts, conflicting grants or unexpected schemas block import. Slopack checks the restored catalog, logins and grants. Use `verify --level application` with meaningful queries and file checks to test actual rows and uploads. A failed import may leave a partially initialized target. Retry in a fresh directory.

## PostgreSQL

### Dump and restore

`pg_dump` and `pg_restore` run inside the database service through `docker compose exec -T`. That client is the server's own version, so the client and server majors always match, and no port is published. The dump is in custom format (`-Fc`) and streams over stdout; restore streams over stdin. stdout and stderr stay separate, and exit codes are passed through: dumping a database that does not exist exits with 1.

For `--consistency quiesced`, snapshots and checkpoints use `pg_dump -Fc -Z1`
to reduce the time writers are stopped. This can produce a larger dump.
Live captures use the PostgreSQL default compression. Both use the same
restore path and full stream check. The optional `resources[].capture_ms`
in JSON reports is elapsed time for that resource's capture step, including
streaming and inline checks, rounded down to whole milliseconds. It excludes
the final archive integrity check and is not a measure of downtime.

In the spike, a database with one million rows dumped to 26 MB in 1.0 s and restored in 2.9 s.

**Capture check.** `pg_restore --list` reads only the table of contents, and a dump cut to its first megabyte still passed it with exit code 0. After a dump, slopack therefore reads the whole dump with `pg_restore -f /dev/null`. This caught both a truncated dump (`end of file`) and one flipped byte (`incorrect data check`).

**Restore.** Each database is created from `template0` with its original owner, encoding, and locale, then restored with `--exit-on-error --single-transaction`, so a failure leaves nothing behind. Without the roles, restore stops at the first `OWNER TO` with `role "app_owner" does not exist`, so the roles are created first. A database that already exists, such as the one the official image creates from `POSTGRES_DB`, is restored into only if it is empty and has the same settings.

### Servers and databases

Each `db.postgresql` resource describes a single PostgreSQL server running as a Compose service. Slopack dumps each connectable, non-template database, including `postgres`. This also keeps a database containing only functions or extensions. The `exclude` list explicitly omits databases and each omission produces a warning. A restore refuses to import over existing user relations, including in `postgres`.

Each database is dumped on its own, so the snapshot is consistent within each database, not across them.

### Data directory

Slopack uses `PGDATA` from the Compose service environment, including values supplied by `env_file`. Versioned PostgreSQL images default to `/var/lib/postgresql/data` through 17 and `/var/lib/postgresql/<major>/docker` from 18. Set an absolute `PGDATA` in Compose for custom layouts. Slopack assigns the database to the deepest mount covering that directory. Outer mounts hidden from the database by this mount keep their own files. A database bind mount produces `compose.database_bind_mount`.

A mount that covers a wider directory, including the usual PostgreSQL 18 parent mount, can contain files beside the database. Shared data mounts, mounts inside `PGDATA` and ambiguous standard mounts on unversioned images also need review. Slopack saves the logical dump, reports `compose.not_captured` and marks the result `partial`. Back up unrelated files separately or put them on their own mount.

### Authentication

The official image trusts local socket connections inside the container, so `pg_dump` needs no password there. An image with a stricter `pg_hba.conf` needs a password. slopack passes it as `docker compose exec -e NAME`: only the variable name appears in arguments, and the value stays in the environment of the `docker` client. The spike confirmed that the password appears in no process arguments on the host or in the container.

### Roles

Roles are captured from the catalog, not by replaying `pg_dumpall --globals-only`: name, attributes (`LOGIN`, `CREATEDB`, `CREATEROLE`, `REPLICATION`, `BYPASSRLS`, `INHERIT`, connection limit), whether a password is set, and memberships with their `ADMIN`, `INHERIT`, and `SET` options. The bootstrap superuser, `POSTGRES_USER`, is not captured: every server has one. Another superuser, or a role whose name needs quoting, blocks the snapshot with `postgresql.unsupported_role`.

Password hashes are never stored. Which secret holds which role's password cannot be guessed, so `passwords` in the resource's config maps a role to a variable of the service's environment, which the snapshot checks is set. A role with a password but no mapping is restored without one, and the snapshot is partial (`postgresql.password_not_captured`).

On restore, before it changes anything, slopack reads each mapped variable in the restored service with `printenv`, so the password never appears in process arguments. It computes the SCRAM-SHA-256 verifier itself and sends only that in `ALTER ROLE … PASSWORD`, so the password does not reach the server or its log. A variable that is not set blocks the restore with `postgresql.password_missing`. PostgreSQL normalizes passwords with SASLprep before hashing them, which slopack does not implement, so only passwords of printable ASCII are supported. A role that exists on the server already is left as it is.

### Versions, locale, and collation

`pg_restore` checks neither direction: a 17 dump restored into 18, and a 19 dump restored into 17. slopack enforces the rules itself. The server exists only once the restored project starts it, so the checks run then, before slopack changes anything on it, and block the restore with `postgresql.incompatible`, which lists every difference:

- the PostgreSQL major version;
- the encoding, locale provider, `LC_COLLATE`, `LC_CTYPE`, and ICU or builtin locale of a database that already exists; a new database is created with the settings of the snapshot;
- the C library family and version of the image, for databases with the `libc` provider and a locale other than `C`, `POSIX`, or `C.UTF-8`, which sort the same everywhere;
- the owners and granted roles, which must be in the snapshot or on the server.

The ICU version is not compared yet.

The C library is in the list because the collation name is not enough. `postgres:17-alpine` (musl) and `postgres:17` (Debian, glibc 2.41) both report provider `libc` and collation `en_US.utf8`, but they sort differently:

| Image | `ORDER BY` of `a B _c ä Z b` |
|---|---|
| `postgres:17-alpine` (musl) | `B Z _c a b ä` |
| `postgres:17` (glibc 2.41) | `a ä b B _c Z` |

A logical restore rebuilds indexes, so the data would be intact, but sorting and uniqueness in the application would silently change. musl also reports no collation version (`datcollversion` is empty), so slopack records the C library from inside the container, for example from `ldd --version`.

### Extensions

The dump creates extensions without versions. slopack records the extensions and their versions at capture time. Before restore, it checks them against `pg_available_extensions` in the target and blocks if one is missing. The official images ship contrib extensions such as `pgcrypto` and `citext`, but not `postgis` or `vector`.

### Not covered by the spike

- Database-level settings and grants (`ALTER DATABASE … SET`, `GRANT CONNECT`) and role settings (`ALTER ROLE … SET`).
- Tablespaces, non-default schemas with mixed owners, and large objects.
- Throughput on databases larger than a few hundred megabytes.
