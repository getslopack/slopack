# .slopack.yaml

Slopack 0.1.0-alpha.5 reads config versions 1 and 2. Use version 2 for new projects and for `source.required`.

The config is optional: most projects with one plain Compose setup, or one stack slopack recognizes, such as a Node.js application, need none at all. When `slopack inspect` or a snapshot reports an issue that configuration resolves, such as two compose files or an undeclared PostgreSQL service, it shows the fragment to add, in `config_fragment` of the JSON report. For a project without the file, the fragment is a whole file, with `config_version` and `project`. Placeholders in capitals, such as `USER`, must be replaced. slopack never writes or changes this file.

Do not put passwords or tokens in it. Secrets stay in the files listed under `secrets.files`.

## Parsing rules

The file must be one YAML document of at most 1 MiB. Unknown fields, duplicate keys, anchors, and aliases are errors. Invalid config fails with code `config.invalid`.

## Fields

| Field | Required | Meaning |
|---|---|---|
| `config_version` | yes | Use `2`. Existing version `1` files remain valid without `source.required`. |
| `project` | yes | Project name. |
| `runtime.adapter` | if `runtime` is set | Runtime adapter ID: `runtime.compose` or `runtime.recipe`. |
| `runtime.config` | no | Settings of the runtime adapter, validated by the adapter. |
| `resources[].id` | yes | `<kind>:<name>`, unique in the file. |
| `resources[].kind` | yes | Must match the prefix of `id`. |
| `resources[].adapter` | yes | Adapter ID, for example `db.postgresql`. |
| `resources[].required` | yes | `true` or `false`, always explicit. A required resource that cannot be captured makes the snapshot incomplete. |
| `resources[].config` | no | Settings of the adapter, validated by the adapter. |
| `source.include` | no | Patterns brought back after the default exclusions; see [archive-format.md](archive-format.md#file-trees). |
| `source.required` | no | Requires `config_version: 2`. Exact worktree paths, for example `[uploads, assets/logo.svg]`. Use clean project-relative paths with forward slashes, without a trailing slash or glob patterns. A required directory may be empty. `inspect` and capture check these paths. Missing or excluded paths block the snapshot. Files owned by another resource, such as a secret or a declared SQLite database, belong in that resource's config. |
| `source.exclude` | no | Patterns dropped on top of the default exclusions. They win over `source.include`. |
| `secrets.files` | no | Project-relative secret files. The default is `.env` when present. Use the spelling on disk. |
| `checks[]` | no | Application checks, which `verify --level application` runs in its sandbox once the project is up. The snapshot keeps them in the manifest. By `type`: `http` takes `service`, `port` (1–65535), `path` (starts with `/`, printable ASCII without spaces) and `expected_status` (100–599), and sends `GET http://<service>:<port><path>` from inside the service's network, without following redirects; `exec` takes `service` and `command`, an argument list run in the service, which passes if it exits with 0. For a `runtime.recipe` runtime, leave `service` out: `http` goes to the application on this machine, on the port it was started on if `port` is its health port, and `exec` runs in its directory with its toolchains; `sql` takes `resource`, a database resource declared under `resources`, `query`, and an optional `expected`, which the query's output, unaligned and without headers, must equal. Fields of another type are refused. Each check has a minute. |
| `external_dependencies[]` | no | Services slopack cannot back up: `id` (`external:<name>`), `kind: external`, `required`, `restore: manual`. Validated, but not used. |
| `platforms` | no | The only systems the project can be restored on: `darwin`, `linux`, `windows`. Leave it out for any system. |

Paths in `source` and `secrets` are relative to the project root and cannot leave it.

`platforms` is for a project that works on some systems only, for example one that runs Windows containers. The archive records it as `restore_platforms` with the reason `snapshot.declared_platform`, and restore on another system stops before it writes anything; see [archive-format.md](archive-format.md#restore-platforms). The list must include the system the snapshot is taken on, or the snapshot fails with `snapshot.platform_excluded`.

The current binary supports `runtime.adapter: runtime.compose` with `runtime.config.files`, `env_files`, and `profiles`, which choose the compose files, env files, and profiles docker compose runs with, and override the running stack (see [compatibility.md](compatibility.md#which-compose-files)); `runtime.config.quiesce.keep`, the services a quiesced snapshot leaves running (see [compatibility.md](compatibility.md#quiesced-snapshots)); `runtime.recipe` runtimes; `db.postgresql`, `db.mysql` and `db.mariadb` resources, one per database service; and `db.sqlite` resources.

A project without `runtime` and without a compose file gets a `runtime.recipe` runtime, `runtime:main`, if a recipe recognizes it (see [compatibility.md](compatibility.md#stacks-without-docker)). Set `runtime.adapter: runtime.recipe` to choose the recipe or change its commands, or declare `resources[]` with `kind: runtime` and `adapter: runtime.recipe`, for an application next to a Compose project or in a subdirectory. Its `config`:

| Key | Required | Meaning |
|---|---|---|
| `recipe` | no | The recipe's id, such as `node` or `python`. Without it, the one that recognizes `dir` is used. |
| `dir` | no | The runtime's directory in the project, for a monorepo. |
| `start`, `build` | no | Commands that replace the recipe's: `run`, an argument list, and `env`. They may use `${pm}`, `${port}`, and `${toolchain.<name>.version}`. |
| `port` | no | The port the application listens on, instead of the recipe's default. |

Each file must belong to a single resource. Keep secrets and SQLite files outside
the root `.slopack/` and `.git/` directories. A SQLite resource also owns its
`-wal`, `-shm` and `-journal` paths. Duplicate declarations and aliases that
would also export a secret through the worktree stop capture. If an optional
resource cannot be captured, the snapshot stays available with a `partial`
result and an explanation that follows it through verification and restore.

A `db.sqlite` resource is an SQLite database file of the project, copied with SQLite's online backup and left out of the source. Its `config` has one key, `path`, the file relative to the project. A snapshot needs `sqlite3`; a restore does not.

Without `resources`, each recognized PostgreSQL, MySQL or MariaDB server in the Compose project is captured as `database:<service>` with the default settings below; see [compatibility.md](compatibility.md#supported-subset). Declare resources to change the settings, or to leave a service out.

A `db.postgresql` resource captures the server's roles and each connectable, non-template database, including `postgres`. Additional local named volumes such as `/imports` are captured separately. Configure the database with these keys under `config`.

| Key | Required | Meaning |
|---|---|---|
| `service` | yes | The Compose service that runs the server. |
| `user` | no | The role slopack connects as; it must be a superuser. By default, `POSTGRES_USER` of the service's environment, or `postgres`, as the image sets the server up. |
| `database` | no | The database slopack connects to; `postgres` by default. |
| `exclude` | no | Databases to leave out of the snapshot. Each one is reported. |
| `passwords` | no | For each role with a password, the variable of the service's environment that holds it, for example `{app_ro: APP_RO_PASSWORD}`. Without it, the role is restored without a password, and the snapshot is partial (`postgresql.password_not_captured`). |

## Unsupported databases and Redis caches

Run `slopack inspect` before capture. A detected database without a logical dump or an unmatched connection variable makes the result `partial` (exit 4). Save and test a database-native backup separately. [Database detection](compatibility.md#database-detection) describes the signals and limitations.

If a Redis service is **only a cache** and the application can regenerate every key, list its Compose service name under `runtime.config.rebuildable_caches`.

```yaml
config_version: 2
project: shop
runtime:
  adapter: runtime.compose
  config:
    rebuildable_caches: [cache]
```

This changes the Redis finding for `cache` to an informational warning (`compose.rebuildable_cache`). Slopack still copies eligible files and named volumes and still reports other uncovered data. Regenerate the cache if needed. Leave this list empty for queues, sessions or any keys that must survive a restore. Unknown names, duplicate entries and services without a recognized Redis server image are configuration errors.

## MySQL and MariaDB

For WordPress, keep uploads on a local named volume or a bind mount inside the project. Mounting `/var/www/html` also keeps themes and plugins. The database server needs its own data directory. Slopack dumps every application schema on the server in a single invocation. Use `database` to select the schema for SQL checks.

```yaml
config_version: 2
project: blog
resources:
  - id: database:blog
    kind: database
    adapter: db.mysql
    required: true
    config:
      service: db
      database: blog
checks:
  - type: sql
    resource: database:blog
    query: "SELECT COUNT(*) > 0 FROM wp_posts WHERE post_type='post' AND post_status='publish'"
    expected: "1"
```

Use `db.mariadb` for MariaDB. Adjust the table prefix and the check to your site. The [MySQL fixture](../tests/fixtures/wordpress-mysql/.slopack.yaml) and [MariaDB fixture](../tests/fixtures/wordpress-mariadb/.slopack.yaml) also verify a known upload by SHA-256.

| Key | Required | Meaning |
|---|---|---|
| `service` | yes | The Compose service running the server. |
| `database` | no | Default schema for SQL checks. Defaults to the first application schema in binary name order. |
| `passwords` | no | Map additional usernames to password variable names in the database container, e.g. `{reader: READER_PASSWORD}`. |
| `lock_all_tables` | no | Defaults to `false`. Enabling this takes a global read lock for the dump and can block writes to the whole server. Required for MyISAM or MariaDB Aria tables. |

Add checks before capture so the snapshot includes them. The sample query above requires at least one published post. To test a particular post and its upload, check the post by ID and add an `exec` check for the expected file hash as in the fixtures.

Pause outside writers during capture. From the running project, create a fresh archive and review the verification plan.

```sh
slopack inspect
slopack snapshot --consistency quiesced --output ../blog.slopack
slopack verify ../blog.slopack --level application --dry-run
```

After reviewing the plan, run `slopack verify ../blog.slopack --level application` and approve it at the prompt. Slopack restores an isolated copy and runs the saved checks. See [server and account requirements](compatibility.md#mysql-and-mariadb).

## Examples

A Compose project with PostgreSQL:

```yaml
config_version: 2
project: my-app
runtime:
  adapter: runtime.compose
  config:
    files: [compose.yaml]
    quiesce:
      keep: [proxy]
resources:
  - id: database:main
    kind: database
    adapter: db.postgresql
    required: true
    config:
      service: db
      user: app
      passwords:
        app_ro: APP_RO_PASSWORD
secrets:
  files: [.env]
checks:
  - {type: http, service: web, port: 3000, path: /health, expected_status: 200}
  - {type: exec, service: web, command: [node, scripts/check.js]}
  - type: sql
    resource: database:main
    query: select count(*) from users
    expected: "1"
```

A Python application without Docker, with an SQLite database:

```yaml
config_version: 2
project: api
runtime:
  adapter: runtime.recipe
  config:
    recipe: python
    start: {run: [uv, run, --no-sync, uvicorn, main:app, --port, "${port}"]}
resources:
  - id: database:main
    kind: database
    adapter: db.sqlite
    required: true
    config:
      path: data/app.db
checks:
  - {type: http, port: 8000, path: /health, expected_status: 200}
  - {type: sql, resource: database:main, query: select count(*) from users, expected: "1"}
```
