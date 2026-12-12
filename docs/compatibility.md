# Compatibility

**Status:** draft. Started by the Compose spike; other sections follow from the PostgreSQL and sandbox spikes. Nothing here is a support promise until it is tested in CI.

## Tested environments

| Component | Version | Notes |
|---|---|---|
| Docker Desktop (macOS, linux/arm64 engine) | 29.4.1 | Spike only, not CI. |
| Docker Compose | v5.1.3 | Built on compose-go v2.10.2. |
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
