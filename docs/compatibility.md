# Compatibility

**Status:** draft. Started by the Compose spike; other sections follow from the PostgreSQL and sandbox spikes. Nothing here is a support promise until it is tested in CI.

## Tested environments

| Component | Version | Notes |
|---|---|---|
| Docker Desktop (macOS, linux/arm64 engine) | 29.4.1 | Spike only, not CI. |
| Docker Compose | v5.1.3 | Built on compose-go v2.10.2. |
| PostgreSQL (official images) | 17.12, 18.7, 19.0 on Alpine; 17.12 on Debian | Spike only, not CI. |
| age file format | v1, post-quantum recipients | Reading needs age 1.3 or later outside slopack. |

Docker Compose v2 is not tested. The current Compose line is v5.

## Docker Compose

### How slopack talks to Compose

slopack runs the `docker compose` CLI of the host, with each argument passed separately and no shell. It does not parse compose files with its own copy of `compose-go`.

The reason is that the CLI defines what actually runs. Compose v5.1.3 is built on compose-go v2.10.2, while the current Compose (v5.8.1) uses v2.17.0 and the latest library is v2.18.0. A parser built into slopack would interpret files by its own version, not the user's, and could snapshot a different stack from the one that runs.

| Need | Command |
|---|---|
| Effective configuration | `docker compose -f … --profile … config --format json` |
| Report without secrets | the same with `--no-interpolate --no-env-resolution` |
| Required variables | `config --variables` |
| Running containers | `ps --format json` (one JSON object per line) and `docker inspect` |
| Running stack differs from the files | `up -d --dry-run --no-build --pull never` |

The effective configuration contains secrets. Interpolated values and `env_file` contents are inlined, for example a database URL with its password. slopack treats it as a secret: it never logs or prints it and stores it only inside the encrypted archive. The output without interpolation keeps `env_file` paths and `${VAR}` references, so `inspect` uses it for reports. It cannot be used for security checks, because a mount source like `${DATA_DIR}` stays unresolved there.

Matching the running stack to the files uses container labels: `com.docker.compose.project`, `project.config_files`, `project.working_dir`, and the image ID of each container. To detect drift, slopack runs `up --dry-run` and looks for `Recreate`. The spike confirmed that this does not touch containers.

`config --hash` cannot be used for drift. In v5.1.3 it differs from the container's `config-hash` label for every service with `env_file`, even when Compose itself considers the container up to date.

`include` and `extends` are already resolved in `config` output, so the files they reference are not listed anywhere. slopack finds them by reading the `include` and `extends.file` keys of the source compose files, recursively. Every referenced file must be inside the project root.

### Supported subset

Service keys are checked against an allowlist. A key that is not listed here is unsupported until it is tested; an unsupported key in a required service blocks a complete snapshot.

**Supported:** `image`, `build` with a context inside the project, `command`, `entrypoint`, `environment`, `env_file` inside the project, `ports`, `expose`, `depends_on`, `healthcheck`, `profiles`, `restart`, `working_dir`, `user`, `labels`, `networks` that the project creates, `secrets` and `configs` with a `file` inside the project.

**Volumes:** named volumes the project creates with the `local` driver, and bind mounts whose source is inside the project root.

**Allowed with changes in verify and restore:** `container_name` and published `ports`. They would collide with the original stack, so the verification configuration drops them.

**Blocked:**

- `privileged`, `cap_add`, `security_opt`, `devices`, `userns_mode: host`
- `network_mode` `host`, `service:…`, or `container:…`; `pid: host`; `ipc: host`
- the Docker socket or any bind mount outside the project root
- external volumes and networks, and volume drivers other than `local`
- `include` or `extends` pointing outside the project root

All of these appear as plain keys in `config --format json`, so the checks need no extra parsing.

## PostgreSQL

### Dump and restore

`pg_dump` and `pg_restore` run inside the database service through `docker compose exec -T`. That client is the server's own version, so the client and server majors always match, and no port is published. The dump is in custom format (`-Fc`) and streams over stdout; restore streams over stdin. stdout and stderr stay separate, and exit codes are passed through: dumping a database that does not exist exits with 1.

In the spike, a database with one million rows dumped to 26 MB in 1.0 s and restored in 2.9 s.

**Capture check.** `pg_restore --list` reads only the table of contents, and a dump cut to its first megabyte still passed it with exit code 0. After a dump, slopack therefore reads the whole dump with `pg_restore -f /dev/null`. This caught both a truncated dump (`end of file`) and one flipped byte (`incorrect data check`).

**Restore.** Each database is created from `template0` with its original owner, then restored with `--exit-on-error --single-transaction`, so a failure leaves nothing behind. Without the roles, restore stops at the first `OWNER TO` with `role "app_owner" does not exist`.

### Authentication

The official image trusts local socket connections inside the container, so `pg_dump` needs no password there. An image with a stricter `pg_hba.conf` needs a password. slopack passes it as `docker compose exec -e NAME`: only the variable name appears in arguments, and the value stays in the environment of the `docker` client. The spike confirmed that the password appears in no process arguments on the host or in the container.

### Roles

Roles are captured from the catalog, not by replaying `pg_dumpall --globals-only`: name, attributes (`LOGIN`, `CREATEDB`, `CREATEROLE`, `REPLICATION`, `BYPASSRLS`, connection limit), whether a password is set, and memberships. Superuser roles other than the bootstrap superuser block the snapshot.

Password hashes are never stored. On restore, slopack creates the roles, then sets each password from the project secrets. psql reads it with `\getenv`, so it stays out of process arguments. Which secret holds which role's password cannot be guessed: the `postgres` superuser uses `POSTGRES_PASSWORD`, and other roles need an explicit mapping in the adapter config. A login role with a password but no mapping is a missing prerequisite.

The password still reaches the server as plain text in `ALTER ROLE … PASSWORD`, and if that statement fails, the server may log it. The implementation should compute the SCRAM-SHA-256 verifier in slopack and send only the verifier.

### Versions, locale, and collation

`pg_restore` checks neither direction: a 17 dump restored into 18, and a 19 dump restored into 17. slopack enforces the rules itself and blocks before restore if any of these differ between snapshot and target:

- the PostgreSQL major version;
- the database encoding, locale provider, `LC_COLLATE`, and `LC_CTYPE`;
- the C library family and version of the image.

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
