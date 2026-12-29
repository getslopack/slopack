# Error codes

**Status:** draft. Codes are added as the stages that raise them are built. The rules below are fixed.

Every issue in a report carries a stable code, a severity, the resource ID if one applies, and a redacted message. Programs and agents branch on the code and the exit code. The message is for people and may change in any release.

## Rules

- A code is `<area>.<name>`, lower case, with words joined by `_`, for example `plan.missing_feature`.
- A code is never renamed and never reused for a different meaning. A code that is no longer raised stays listed here as retired.
- Adding a code is a compatible change. Clients must handle codes they do not know by their severity.
- Messages never contain secret values. They may name a secret, a resource, or a file.

## Severity

| Severity | Meaning |
|---|---|
| `error` | Bad input, or something went wrong while running. The operation stopped. |
| `blocker` | The operation cannot be done safely as requested: a missing adapter or prerequisite, an unsafe environment, an incompatible target, or no approval. Nothing was changed. |
| `warning` | The operation can proceed, but the report must say what it does not cover. |

## Exit codes

| Code | Meaning | JSON `status` |
|---|---|---|
| 0 | The requested operation finished in the stated scope. | `passed` |
| 1 | Running, checking, or cleaning up failed. | `failed` |
| 2 | Invalid arguments or configuration. The operation did not start. | `failed` |
| 3 | Blocked: an unsupported feature, a missing prerequisite, safety, or approval. | `blocked` |
| 4 | Partial: the operation finished, but some resources or checks are not covered, or manual actions remain. | `partial` |

If a run has several issues, the exit code is the first that applies, in this order: 2, 1, 3, 4, 0. A successful snapshot exits with 0. That says nothing about whether the snapshot was restored or booted; the report shows which verification level was reached.

## Codes

Each code has a default exit code. An isolated blocker exits with 3. If a resource fails during execution, the failed resource takes precedence and the command exits with 1. A warning alone leads to 4 only when it means part of the requested scope was not covered.

### Input

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `input.usage` | error | 2 | The command line is not valid: an unknown command or flag, a missing argument, or an identity file that is not an age identity file. |
| `checkpoint.protected` | blocker | 3 | The selected ID is not eligible for pruning. Only unpinned checkpoints older than a complete snapshot that still passes integrity checks can be deleted. Check `history` and `prune --dry-run`. |
| `key.created` | warning | 0 | `snapshot` was given no key, or `key` was run, and created yours in `~/.config/slopack/key.agekey` (or `$XDG_CONFIG_HOME/slopack`). The archive opens only with it: keep a copy somewhere safe, and pass it with `--identity` on another machine. |
| `input.unreadable` | error | 2 | A file named on the command line, such as the archive, an identity file, or a recipients file, cannot be read. |

### Configuration

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `config.invalid` | error | 2 | `.slopack.yaml` cannot be read or does not match the schema. The message names the field. |

### Resources and graph

These come from discovery and adapters, not from the user: the configuration rejects duplicate IDs before the graph is built. They point to a bug in slopack or an adapter.

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `resource.invalid` | error | 1 | A resource has no ID, an ID that does not match its kind, no adapter, or duplicate dependencies. |
| `capability.invalid_phase` | error | 1 | Capabilities name a phase that does not exist. |
| `graph.duplicate_resource` | error | 1 | Two resources share an ID. |
| `graph.missing_dependency` | error | 1 | A resource depends on a resource that is not in the graph. |
| `graph.cycle` | error | 1 | Resource dependencies form a cycle. The message lists the cycle. |

### Adapters

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `registry.invalid_adapter` | error | 1 | A descriptor is incomplete, or declared phases do not match the implemented interfaces. |
| `registry.duplicate_adapter` | error | 1 | Two adapters share an ID. |
| `registry.adapter_not_found` | blocker | 3 | No adapter has the requested ID, or none matches the kind and features. |
| `registry.adapter_kind_mismatch` | error | 2 | A resource names an adapter that handles another kind. |
| `registry.ambiguous_adapter` | blocker | 3 | Several adapters match a resource. The resource must name one in `.slopack.yaml`. |

### Planning

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `plan.unsupported_operation` | blocker | 3 | The resource's adapter does not support a phase the operation requires. |
| `plan.missing_feature` | blocker | 3 | The adapter lacks a feature the operation requires. |
| `plan.dependency_unavailable` | blocker | 3 | A required resource depends on a resource that cannot take part in the operation. If the resource is optional, it is skipped with a warning instead. |
| `plan.approval_required` | blocker | 3 | A mutating run without a terminal was started without `--approve <plan_id>`. `--json` alone is not approval. |
| `plan.stale` | blocker | 3 | The plan computed for the run differs from the plan named by `--approve`. Nothing was changed. |

`plan_id` covers the operation, ordered steps, checks, commands, and the codes and resources of skipped resources and blockers. Restore plans also bind the verified manifest (including snapshot ID and artifact hashes) and the physical destination path. If either changes, repeat `--dry-run --json` and review the new plan before approving it. Rewording a planner message does not invalidate an approval.

### Operations

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `restore.files_mismatch` | error | 1 | Restored files or volume contents differ from the per-file inventory. Application startup is stopped. |
| `restore.platform_unsupported` | blocker | 3 | The archive can be restored only on other systems, as its `restore_platforms` say; restore stops before it writes anything. Verify reports it as a warning: integrity does not depend on the system. |
| `restore.target_not_empty` | blocker | 3 | The target of a restore or an extract exists and is not an empty directory. slopack only writes to a missing or empty directory. |
| `extract.not_found` | warning | 0 | The archive holds no file of the project under the paths `extract` was given, or, without `--path`, none of the files that say what the project is for. Nothing was written, except the empty target directory. |
| `restore.unsupported_payload` | blocker | 3 | The archive holds a `payload_version` newer than the resource's adapter in this slopack reads. Restore with a newer slopack. Integrity can still be verified. |
| `snapshot.modes_derived` | warning | 0 | The snapshot was taken on Windows, which keeps no permission bits, so its files have derived ones, and only files Git tracks as executable have an executable bit. Reported by the snapshot, and by a restore on Linux or macOS; run `chmod +x` on other scripts that need it. |
| `snapshot.quiesce_unavailable` | blocker | 3 | `--consistency quiesced` was given, but no runtime of the project can stop its services, for example because the project has no compose file. Take a live snapshot. |
| `snapshot.unknown_writers` | warning | 0 | A quiesced snapshot left something running that may write to the data, such as a database service that publishes its port to the host. The snapshot is consistent only if nothing wrote through it; the manifest records the writers. |
| `snapshot.resume_failed` | warning | 4 | A quiesced snapshot could not start again the services it stopped. The archive is complete, but the services are down: start them by hand, as the manual action says. |
| `snapshot.check_dropped` | warning | 0 | An `sql` check names a resource the snapshot left out, so the manifest does not keep the check. |
| `snapshot.no_context` | warning | 0 | The snapshot would keep none of the files that say what the project is for and how it works: `PROJECT.md`, `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.github/copilot-instructions.md`, `.cursor/rules`, `.kiro/specs`, `openspec`, `specs`, `docs/adr`, or `docs/decisions`. Write one, such as `PROJECT.md`, so that whoever restores the project, a person or an agent, can pick it up. Reported by `inspect` and `snapshot`. |
| `snapshot.not_portable` | blocker | 3 | `--require-portable` was given, and the archive could be restored only on some systems, for a reason in `.slopack.yaml` or in the file names. Nothing is published. |
| `snapshot.platform_bound` | warning | 0 | The archive can be restored only on some systems. The report and RESTORE.md say which and why. |
| `snapshot.platform_excluded` | error | 2 | The snapshot is limited to systems that do not include the one it is taken on, so it could not be restored where it was made. |
| `verify.check_failed` | error | 1 | An application check failed in the sandbox of `verify --level application`. The message names the check and why; the boot level can still be reached. |
| `verify.check_unsupported` | blocker | 3 | An application check has nothing to run it: an `http` or `exec` check needs the project's one runtime, and an `sql` check its database, to run checks. Nothing was started. |
| `verify.no_file_inventory` | warning | 0 | This older tree has no per-file inventory. Its artifact hash is checked. |
| `verify.network_allowed` | warning | 0 | `verify --level boot` or `application` ran with `--allow-network`, so the sandbox could reach outside. |
| `verify.no_checks` | blocker | 3 | `verify --level application` was asked of an archive without application checks. Add `checks` to `.slopack.yaml` and take a new snapshot, or verify at the `boot` level. |
| `verify.unsupported_level` | blocker | 3 | The requested verification level is not available. `verify` checks `integrity`, `boot`, and `application`. |
| `operation.locked` | blocker | 3 | Another slopack operation holds the project lock. |
| `operation.unfinished` | blocker | 3 | A previous operation did not finish. `inspect` and the refused command name it and say how to clean up after it; resume is not implemented. |
| `journal.corrupt` | error | 1 | The operation journal cannot be read. |

### Policy

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `policy.secret_in_args` | error | 1 | A secret value was about to be passed as a process argument. The process was not started. |

### Archive

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `archive.exists` | error | 2 | The output file already exists. slopack never overwrites an archive. |
| `archive.invalid_recipient` | error | 2 | A recipient is not post-quantum, or a passphrase is combined with other recipients. |
| `archive.decrypt_failed` | error | 2 | No given identity or passphrase opens the archive. The archive was encrypted to other keys, or its encryption header is damaged; age cannot tell these apart. |
| `archive.corrupt` | error | 1 | The archive is truncated or was changed. Nothing from it was kept. |
| `archive.invalid` | error | 1 | The archive breaks the format: an unexpected entry, a bad name, parts out of order, data after the end, or content that does not match the manifest. |
| `archive.limit_exceeded` | error | 1 | The archive exceeds an extraction limit, such as entries, total size, or expansion ratio. The message names the limit. |
| `archive.no_space` | error | 1 | Unpacking would leave less free space on the staging filesystem than the reserve. |

### Manifest

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `manifest.invalid` | error | 1 | The manifest does not match the schema of its format version. |
| `manifest.unsupported_format` | blocker | 3 | The archive has a `format_version` this slopack does not read. The message names the version. |

### Trust

An archive signed with `snapshot --sign` holds a signature of its manifest; `verify` and `restore` report who signed it in the report's `signature`, with the status `signed`, `unknown_signer`, `unsigned`, or `invalid`. Signers are trusted in an allowed signers file, or as a GitHub user's keys with `--signer github:<user>`.

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `trust.attest_failed` | error | 1 | `verify --attest` or `snapshot --verify` checked the archive, but could not sign or write its attestation. The report of the check stands. |
| `trust.attestation_invalid` | warning | 0 | An envelope in the archive's `.att` file cannot be read, or none of its signatures holds. It is listed as `invalid` and not trusted. |
| `trust.attestation_mismatch` | warning | 0 | An attestation in the archive's `.att` file names another manifest, so it is about another archive. It is listed as `mismatch` and not trusted. |
| `trust.signature_invalid` | blocker | 3 | The archive's signature does not match its manifest, or its detached signature `app.slopack.sig` does not match the file; or a signature is for another use, or cannot be read. The archive may have been changed after it was signed: the integrity check is blocked, and restore writes nothing. |
| `trust.signature_required` | blocker | 3 | `--require-signature` or `SLOPACK_REQUIRE_SIGNATURE=1` was given, and the archive is not signed, or is signed by a key no allowed signer lists for its date. The integrity check is blocked, and restore writes nothing. |
| `trust.sign_failed` | error | 1 | `ssh-keygen` could not sign the manifest with the signing key: the key is missing, the agent does not hold it, or a hardware key was not touched. Nothing is published. |
| `trust.signers_invalid` | error | 2 | The allowed signers file cannot be read or has a line slopack does not understand, or the keys of a GitHub user cannot be fetched. |
| `trust.unknown_signer` | warning | 0 | The archive is signed by a key no allowed signer lists for its date. The message gives the key's fingerprint: add it to the allowed signers file to trust it. |

### Platform

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `platform.command_not_found` | blocker | 3 | A required program, such as `docker`, is not installed or not in `PATH`. |
| `platform.command_failed` | error | 1 | A program exited with an error. The message ends with the redacted tail of its error output. |
| `platform.unsupported_file` | blocker | 3 | A file to capture is a symbolic link, pipe, socket, or device. Only regular files and directories are supported. Exclude it or replace it with a regular file. |
| `platform.file_changed` | error | 1 | A file changed while it was captured. Capture again when nothing writes to it. |
| `platform.file_exists` | blocker | 3 | A restored file already exists in the target. Restore never replaces files; use an empty target. |
| `platform.invalid_tree` | error | 1 | A file tree is malformed or contains an unsupported project path, such as a name with a literal backslash. |

### Compose runtime

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `compose.ambiguous_files` | blocker | 3 | slopack cannot tell which compose files the project runs with: it has more than one default compose file, or only files of environments such as `docker-compose.prod.yml`, or Compose runs it as several projects. Choose with `--compose-file`, or name the files in `.slopack.yaml`. |
| `compose.database_bind_mount` | warning | 0 | A declared PostgreSQL, MySQL or MariaDB server stores data in a bind mount inside the project. Its logical dump covers the data directory, which the source copy excludes. |
| `compose.database_volume` | warning | 0 | An undeclared database service uses this raw volume. The copy may be inconsistent during a live snapshot. Even a stopped copy requires compatible server software. Declare the database for a logical dump. |
| `compose.image_conflict` | blocker | 3 | A restore of a snapshot taken with `--offline` would name an image it loads, but the name already stands for another image here. slopack never replaces a name; remove or rename the other image, then restore again. |
| `compose.image_loaded` | warning | 0 | A restore, or `verify --level boot`, loaded a service's image from the archive into Docker. It stays there; remove it with `docker image rm` if you do not need it. |
| `compose.image_differs` | warning | 0 | A service's image name stands for another image here than the one the service ran at the snapshot, for example after a newer pull of the same tag. The restore uses the one here. |
| `compose.image_missing` | blocker | 3 | A service's image is not on the machine, and slopack never pulls or builds. At a snapshot with `--offline`, pull or build it first. At a restore, the message names the image to pull; an image built on the machine of the snapshot needs a snapshot taken with `--offline`, or `docker compose build` after restoring. An image pinned by digest (`name@sha256:…`) must be pulled even from a snapshot with images, because `docker load` does not restore its digest name. |
| `compose.image_platform` | blocker | 3 | A service's image is for another OS or architecture than the Docker engine here, such as `linux/amd64` on `linux/arm64`. slopack does not emulate. |
| `compose.image_unpinned` | warning | 0 | A snapshot without images cannot pin a service's image: it is not on the machine, or it was built or loaded there and is in no registry. A restore elsewhere will miss it; take the snapshot with `--offline`. |
| `compose.invalid_argument` | error | 2 | A project name, compose file, service, or variable name is not valid, or a variable would change how `docker` itself runs. |
| `compose.not_isolated` | error | 1 | `verify --level boot` found a running sandbox container that publishes a port, runs privileged or in the host's network, or, without `--allow-network`, sits on a network that can reach outside. The sandbox is removed, and the boot level is not reached. |
| `compose.not_captured` | warning | 4 | Part of the project lives outside it: a bind mount, `env_file`, build context, secret or config file outside the project, a file that `include` or `extends` names outside it, an external volume or network, or a volume with a non-local driver or driver options. Sharing a PostgreSQL data volume with other files also leaves those files out. The snapshot is partial and records a manual action. |
| `compose.outside_project` | blocker | 3 | Compose reads a compose or env file outside the project, which the snapshot cannot keep. Move it into the project. |
| `compose.stack_mismatch` | warning | 0 | The compose files chosen with `--compose-file` or in `.slopack.yaml` are not those the running stack of the project was started with. The snapshot takes the configuration of the chosen files, which may not match the data of the running services. |
| `compose.start_command` | warning | 0 | The restored project was captured with compose files, profiles, or env files that a plain `docker compose up` does not use. The message gives the command that starts it as it was captured. |
| `compose.project_exists` | blocker | 3 | Docker already has containers, volumes, or networks of the Compose project a restore would create. The project name comes from the target directory's name or from `name:` in the compose file. Restore into a directory with another name. |
| `compose.resource_conflict` | blocker | 3 | Before starting services, restore found a Docker name already in use, a fixed port it cannot bind, a bind mount outside the target, an external volume or network, or a volume with driver options or a non-local driver. Use distinct names, free ports and project-local resources. The target files may already be present. |
| `compose.sandbox_refused` | blocker | 3 | `verify --level boot` will not run the project: a service has power over the host (`compose.unsafe`), or the project uses something outside it (`compose.not_captured`). Nothing was started. |
| `compose.unsupported_database` | warning | 4 | An image or data mount indicates a database without a supported logical backup. Verify a separate database-native backup even if the raw volume is copied. |
| `compose.external_database` | warning | 4 | A service has a database connection variable that cannot be matched to a local database service. Check the connection and provide a separate backup. |
| `compose.rebuildable_cache` | warning | 0 | This Redis service is explicitly declared disposable. Its data may need to be regenerated after restore. |
| `compose.undeclared_database` | warning | 4 | No logical dump covers a detected PostgreSQL, MySQL or MariaDB server. Check any custom command and add the suggested resource. The archive is partial. |
| `compose.unsafe` | warning | 0 | A service uses a setting that gives it power over the host, such as `privileged`, `cap_add`, devices, host namespaces, or the Docker socket. The snapshot keeps it; a restored copy will have the same power. |
| `compose.unsupported_key` | blocker | 3 | A service or the project uses a Compose setting slopack does not support yet; see [compatibility.md](compatibility.md#supported-subset). |

### Filesystem source

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `source.excluded_by_default` | warning | 0 | The default exclusions left out dependencies or caches, such as `node_modules`. Install them again after restore, or list them in `source.include`. |
| `source.invalid_argument` | error | 2 | An include or exclude pattern, or a skipped or required path, is not valid, or the worktree is missing from the archive. |
| `source.nested_git` | warning | 4 | A nested Git repository has only its worktree files captured. Back up its history and index separately. |
| `source.changed_while_read` | warning | 4 | Project files changed while they were read, so their copy may mix old and new content. The message names the first ones. Stop what writes them and snapshot again. |
| `source.required_missing` | blocker | 3 | A required worktree path is missing or belongs to another resource. |
| `source.required_excluded` | blocker | 3 | `source.exclude` or a default exclusion drops a required path, or a directory above it. |

### Git source

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `git.invalid_argument` | error | 2 | The repository's metadata or artifacts in the archive are missing or not valid. |
| `git.not_installed` | warning | 4 | The project has `.git`, but git is not installed. The snapshot keeps the files without the history, branches and index. |
| `git.not_root` | warning | 0 | The project is a subdirectory of a Git repository. The snapshot keeps the files without the history. |
| `git.remote_dropped` | warning | 0 | A remote is not kept, because its URL is not http, https, ssh or git, for example a local path. |
| `git.unsupported_state` | blocker | 3 | The repository is in a state a restore cannot reproduce: an unfinished merge, rebase, cherry-pick, revert or bisect; merge conflicts; submodules, LFS, a sparse checkout, assume-unchanged entries, a shallow or partial clone, or a linked worktree. |

### Secret files

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `secrets.invalid_argument` | error | 2 | A secret file is not a clean path inside the project, or the secret files are missing from the archive. |
| `secrets.external_database` | warning | 4 | A project without Compose has a database connection setting in a captured environment file. Back up the referenced database separately. |
| `secrets.missing_file` | blocker | 3 | A secret file named in `.slopack.yaml` does not exist or is not a regular file. |

### MySQL and MariaDB

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `mysql.invalid_argument` | error | 2 | The service, database, image or password mapping is not supported. |
| `mysql.command_failed` | error | 1 | A server command failed. Check client tools, readiness and root credentials inside the database service. SQL and client diagnostics are withheld to protect secrets. |
| `mysql.invalid_dump` | error | 1 | The logical dump or its metadata is missing, incomplete or inconsistent. |
| `mysql.incompatible` | blocker | 3 | The engine, release series, data directory, table name case settings or schema selection is incompatible. |
| `mysql.non_transactional` | blocker | 3 | MyISAM and Aria require explicit consent to lock the server during the dump. |
| `mysql.target_not_empty` | blocker | 3 | The target already contains objects, unexpected databases, unrelated accounts or conflicting privileges. |
| `mysql.account_skipped` | warning | 4 | An account needs a password mapping or manual recovery of unsupported authentication, roles or grants. |
| `mysql.password_missing` | blocker | 3 | A mapped password variable or secret file is missing, invalid or fails the login check. |
| `mysql.catalog_changed` | error | 1 | The database catalog or account grants changed during capture or differ after import. |

### PostgreSQL

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `postgresql.invalid_argument` | error | 2 | A service, database, role, or variable name in the config is not valid, or needs quoting, which is not supported yet; `exclude` or `passwords` names a database or role the server does not have; a password has characters other than printable ASCII; a dump is missing; or the archive's metadata is invalid. |
| `postgresql.dump_unreadable` | error | 1 | `pg_restore` could not read the dump while it was being captured. The snapshot was not written. |
| `postgresql.target_not_empty` | blocker | 3 | The target database already holds tables. Restore never merges data into an existing database. |
| `postgresql.incompatible` | blocker | 3 | The server a restore starts cannot take the snapshot as it is: another PostgreSQL major version; another C library for databases that sort with it; a missing extension; an existing database with other settings; or an owner or role that is neither in the snapshot nor on the server. The message lists every difference. Nothing has been changed on the server. Run the image of the snapshot. |
| `postgresql.unsupported_role` | blocker | 3 | The server has a superuser other than its bootstrap superuser, or a role whose name needs quoting. Neither is supported yet. |
| `postgresql.password_missing` | blocker | 3 | `passwords` maps a role to a variable that the database service does not set, at the snapshot or at the restore. Set it in the service's environment. |
| `postgresql.password_not_captured` | warning | 4 | A role has a password, and `passwords` maps it to no variable. The role is restored without a password: set it after restoring, or map it. |
| `postgresql.database_excluded` | warning | 0 | A database is left out of the snapshot because `exclude` lists it. |
| `postgresql.database_skipped` | warning | 4 | A legacy capture skipped user relations in `postgres`. Take a new snapshot from the original server. Current versions dump `postgres` by default. |

### Recipes

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `recipe.invalid` | error | 2 | A recipe in `~/.config/slopack/recipes` or `.slopack/recipes` breaks the recipe format. The message names the file and the field. |
| `recipe.unsupported_version` | error | 2 | A recipe has a `recipe_version` this slopack does not read. |
| `recipe.invalid_argument` | error | 2 | A `runtime.recipe` runtime's config is not valid: a `dir` outside the project, a port that is not one, or a command that uses a variable it cannot; or the runtime's metadata in the archive is not valid. |
| `recipe.unknown` | error | 2 | The config names a recipe no source provides. The message lists those that exist. |
| `recipe.undetected` | error | 2 | A declared runtime names no recipe, and none recognizes its directory. Name one with `recipe:`. |
| `recipe.ambiguous` | blocker | 3 | Several recipes recognize the project, such as one with both `package.json` and `pyproject.toml`. Name the one to use; the report carries the config fragment. |
| `recipe.no_lockfile` | warning | 0 | The project has no lock file for its package manager, so a restore installs the newest dependencies the manifest allows, not the ones it runs with. Commit a lock file. |
| `recipe.unpinned_version` | warning | 0 | No file pins a toolchain to one release, or the one that does gives a range, such as `>=18`. The snapshot records the version on this machine. Pin it, for example in `.nvmrc` or `.python-version`. |
| `recipe.toolchain_missing` | warning | 0 | A toolchain or package manager does not run on this machine. The snapshot records the release line the project pins, or no version at all, and a restore resolves it then. |
| `recipe.no_start` | warning | 0 | The runtime has no start command, so `restore --start` and `verify --level boot` only install and build it. Add `start:` to its config. |
| `recipe.offline_unsupported` | blocker | 3 | `--offline` was given, and the recipe cannot put the dependencies of the project's package manager into the archive. Take the snapshot without `--offline`. |
| `recipe.mise_missing` | blocker | 3 | The archive's runtime needs toolchains, which slopack installs with [mise](https://mise.jdx.dev), and mise is not installed. Install it and restore again. Nothing has been written. |
| `recipe.not_isolated` | warning | 0 | `verify --on-host` runs a recipe runtime on this machine, not in the sandbox, so its commands can reach the network and the user's files. Approve the plan only for an archive you trust. |
| `recipe.sandbox_unavailable` | blocker | 3 | `verify` runs a recipe runtime in a Docker container, and Docker is not available, or this slopack pins no image for the container. Start Docker, or verify with `--on-host`, which runs the runtime on this machine, unisolated. Nothing has been started. |
| `recipe.sandbox_not_isolated` | error | 1 | After the install, `verify` found the container of a recipe runtime on a network that can reach outside, where nothing should run. The sandbox is removed, and the boot level is not reached. |
| `recipe.other_platform` | blocker | 3 | The archive was taken with `--offline` on another system or architecture, such as `darwin/arm64`, and its dependencies may hold native code for that one only. For `verify`, that includes an archive taken on macOS, since the sandbox runs Linux. Restore it there, verify it there with `--on-host`, or take a snapshot without `--offline`, which installs the dependencies for the machine that restores. Nothing has been written. |
| `recipe.port_in_use` | blocker | 3 | `restore --start` would start the application on a port something else listens on. Stop it, then start the restored project. |
| `recipe.not_healthy` | error | 1 | The application exited after it started, or did not answer its health check in time, or a static site has no `index.html`. The message names its log, in `.slopack/logs` of the target. |

### SQLite

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `sqlite.invalid_argument` | error | 2 | A `db.sqlite` path is not a file inside the project, or the database's metadata in the archive is not valid. |
| `sqlite.missing` | error | 2 | A declared database is not an SQLite file: it is missing, not a regular file, or does not start with SQLite's header. |
| `sqlite.corrupt` | error | 1 | The copy of a database fails SQLite's integrity check. The snapshot was not written. |
| `sqlite.undeclared` | warning | 4 | The project holds an SQLite database no resource declares, so the source copies it as a file, which is inconsistent if it is written meanwhile. The report carries the fragment that declares it. |

### Docker volumes

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `volume.changed_while_read` | warning | 4 | Files in a volume changed while they were copied, so their copy may mix old and new data, and that of a file that shrank ends in zero bytes. The message counts them and names the first. Stop the services that write them and snapshot again. |
| `volume.exists` | blocker | 3 | The volume a restore would create already exists. Restore never writes into an existing volume. |
| `volume.invalid_argument` | error | 2 | A volume resource ID is not `storage:<volume>`, it has no runtime that names its volume, or its metadata in the archive does not match it. |
| `volume.invalid_stream` | error | 1 | The volume stream has a missing terminator, trailing data, an invalid path or a broken hard link. The snapshot was not written. |
| `volume.missing` | blocker | 3 | A volume the compose file declares does not exist yet. Start the project once, so that Docker creates it, and snapshot again. |
| `volume.setid_removed` | warning | 0 | Files in a volume had the setuid or setgid bit. The snapshot keeps them without it. |
| `volume.special_files` | warning | 0 | A volume holds pipes, sockets, or devices. They are left out of the snapshot; the services that use them create them again. |

### Example key-value adapter

`db.kvdir` is the example adapter of [adapters.md](adapters.md). It is not in the binary; its codes appear only in tests.

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `kvdir.invalid_argument` | error | 2 | The directory holds a file that is not a key, or the archive's index is missing, malformed, holds an invalid key, or disagrees with the manifest. |
| `kvdir.target_not_empty` | blocker | 3 | The target directory already holds keys. Restore never merges keys. |

### Internal

| Code | Severity | Exit | Meaning |
|---|---|---|---|
| `internal.unexpected` | error | 1 | An error without a code of its own. It is a bug: every expected failure should have a code. |
