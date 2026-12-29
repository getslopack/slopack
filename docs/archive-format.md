# Archive format

**Status:** draft. Implemented in `internal/archive` and `internal/manifest`; the format may change before the first release. Once released, this document is the contract a third-party reader can implement without slopack's source.

A `.slopack` file is three layers, outermost first:

1. [age v1](https://age-encryption.org/v1) encryption.
2. A zstd stream.
3. A POSIX tar archive in PAX format.

There is no unencrypted index: resource names, the manifest, and all payloads are inside the encryption.

## Encryption

Libraries: `filippo.io/age`.

An archive is encrypted either to one or more **post-quantum age recipients** (`age1pq1…`, ML-KEM-768 + X25519), or to **one passphrase** (age scrypt recipient). The two are never combined; age refuses to mix a passphrase with other recipients.

Not accepted:

- **Classic X25519 recipients** (`age1…` without `pq`). age marks them deprecated and refuses to mix them with post-quantum recipients, so allowing them would mean a file is only as strong as its weakest recipient.
- **SSH recipients** (`ssh-ed25519`, `ssh-rsa`). They are classic, so they cannot be mixed with post-quantum recipients. The `ssh-ed25519` stanza stores 4 bytes of the key's SHA-256 fingerprint in the clear, so anyone holding the archive can match it against published keys such as `https://github.com/<user>.keys`. Keys in ssh-agent cannot be used, and an encrypted SSH key needs an interactive passphrase anyway.

age itself recommends that new systems support only native post-quantum keys. `snapshot` creates the user's own post-quantum key when given none, and `age-keygen` creates other keys, post-quantum by default. A post-quantum public key is about 1,960 characters, so recipients are best passed in a recipients file rather than as a command-line value.

Passphrase archives use scrypt with work factor 2^18 (about one second on a modern machine). Readers accept no higher factor, so a crafted archive cannot demand more work. The passphrase is read only from a terminal without echo.

age authenticates the payload in 64 KiB chunks and detects truncation only at the final chunk. A reader therefore receives plaintext from a damaged or truncated file before the error: in the spike, a file cut in half delivered 511 MiB, and a file missing its last 1,000 bytes delivered 1,023 of 1,024 MiB. See [Reading](#reading) for what follows from this.

## Compression

Library: `github.com/klauspost/compress/zstd`.

Writers use a window of at most 8 MiB. Readers reject frames that declare a larger window. This bounds decoder memory regardless of the archive. In the spike, a 128 MiB-window stream was rejected with `window size exceeded` before any data was delivered.

## Tar layer

- PAX format. A PAX record set is at most 1 MiB, which Go's `archive/tar` enforces.
- **Regular files only.** Directories are implied by paths. Symlinks, hardlinks, devices, FIFOs, and sparse entries are rejected in this layer. Payloads that need them, such as a worktree or a volume, carry their own inner tar inside a regular file, with the rules described in the extraction policy.
- **Names are assigned by slopack**, never taken from user input. A name is `/`-separated, relative, at most 512 bytes, and each component matches `[A-Za-z0-9][A-Za-z0-9._-]{0,127}`. A name must not repeat, including case-insensitively.
- **`manifest.yaml` is the last entry**, but for its signature. Payload hashes and sizes are computed while writing, so the manifest can describe every earlier entry.
- **`manifest.sig`**, from `format_version` 2, may follow the manifest: an SSHSIG ([PROTOCOL.sshsig](https://github.com/openssh/openssh-portable/blob/master/PROTOCOL.sshsig)) of the manifest's bytes in the namespace `slopack-archive@getslopack.dev`, armored as `ssh-keygen -Y sign` writes it. The manifest holds the hash of every artifact, so it signs the whole archive. It is inside the encryption, so only recipients learn who signed. It is the one entry allowed after the manifest, at most once.

### Artifacts and parts

Every file in the archive other than the manifest is an **artifact** with a path such as `RESTORE.md` or `resources/database-main/app.dump`. An artifact is stored as consecutive tar entries named `<path>.part-000000`, `<path>.part-000001`, and so on, which the reader joins in order:

- Every part except the last is exactly 16 MiB (16,777,216 bytes). The last part holds 1 byte to 16 MiB. An empty artifact is a single empty part.
- Parts of one artifact are adjacent, start at `000000`, and have no gaps.
- The naming rules apply to the part names, so an artifact path is at most 500 bytes and its last component at most 116.

Parts let slopack write a stream of unknown length, such as a database dump, while holding at most one part in memory, without first writing it to disk unencrypted. Tar needs each entry's size before its content.

The manifest lists every artifact with its path, total size, and SHA-256 over the joined content: `files` for artifacts outside `resources/`, and each resource's `artifacts` for its own namespace `resources/<namespace>/`. A namespace belongs to one resource. It is the resource ID with `:` replaced by `-`, for example `resources/database-main/` for `database:main`.

`RESTORE.md` is plain Markdown for a person who has the archive and nothing else: the resources it holds, what the snapshot could not keep, and the commands to verify and restore it. It never contains secret values.

### Restore platforms

`project.platform` is the system the snapshot was taken on. An archive that can be restored only on some systems also has `project.restore_platforms`:

```yaml
project:
  name: app
  platform: {os: windows, architecture: amd64}
  restore_platforms:
    os: [windows]
    reasons:
      - code: snapshot.declared_platform
        message: .slopack.yaml lists windows
    omitted: 0
```

- `os` lists the systems by Go name (`darwin`, `linux`, `windows`), sorted. It always includes the system the snapshot was taken on, and never lists all of them: such an archive has no `restore_platforms`.
- `reasons` holds up to 20 reasons, each a code and a one-line message; `omitted` counts the rest.

Limits come from `platforms` in [`.slopack.yaml`](config.md) (reason `snapshot.declared_platform`) and from the names of the captured files (`source.filesystem`, `secrets.files`):

| Reason | Excludes | Names |
|---|---|---|
| `platform.name_not_portable` | Windows | `CON`, `PRN`, `AUX`, `NUL`, `COM1`–`COM9`, `LPT1`–`LPT9`, in any case and with any extension; names with `<>:"\|?*` or control characters; names that end with a dot or a space |
| `platform.case_conflict` | macOS and Windows | Two names in one directory that differ only in case: their file systems do not tell them apart by default |

A name never excludes the system the snapshot is taken on, where it exists. Not checked yet: names that differ only in Unicode normalization, and paths longer than Windows allows by default (260 characters). A dry run knows only the declared limits; names are checked during the capture.

The snapshot warns with `snapshot.platform_bound`, and RESTORE.md lists the systems and reasons. On any other system, restore stops with `restore.platform_unsupported` before it writes anything, and verify reports the same code as a warning. With `--require-portable`, the snapshot stops with `snapshot.not_portable` instead and publishes nothing. The field is a statement by the producer, not a defense: an archive that claims to be portable is still checked entry by entry when it is restored.

### Manual actions

What the snapshot could not keep, such as data a service writes to a bind mount, is a manual action in its report. Since `format_version` 2, the manifest records each one with its resource and code, which may be empty, and a one-line message:

```yaml
manual_actions:
  - resource: runtime:main
    code: compose.not_captured
    message: service "cache" keeps data in the bind mount ./cache, which is not in the snapshot
```

RESTORE.md lists them, and a restore reports them again as manual actions, so its result is `partial`. An archive without them has no `manual_actions`.

### Checks

Since `format_version` 2, the manifest keeps the application checks of `.slopack.yaml`, in the form of [config.md](config.md), for `verify --level application`. An `sql` check must name a resource of the manifest; one whose resource the snapshot left out is dropped with `snapshot.check_dropped`. An archive without checks has no `checks`.

```yaml
checks:
  - {type: http, service: web, port: 3000, path: /health, expected_status: 200}
  - {type: sql, resource: database:main, query: select count(*) from users, expected: "1"}
```

### Consistency

Since `format_version` 2, the manifest records how the data was captured. A live snapshot records only `mode: live`. A quiesced one, taken with `--consistency quiesced`, records the interval in which the writers were stopped, how each runtime stopped them, what may still have written, and whether everything was started again:

```yaml
consistency:
  mode: quiesced
  started_at: "2026-12-15T10:00:01.120Z"
  ended_at: "2026-12-15T10:00:04.870Z"
  runtimes:
    - resource: runtime:main
      method: docker compose stop
      stopped: [web, worker]
      running: [db]
  unknown_writers:
    - service "db" keeps running for its dump and publishes ports, so clients outside the project can write to it
  resumed: true
```

RESTORE.md states the mode. Older archives have no `consistency`; they were live.

### Environment, engines, bindings, and secrets

Since `format_version` 2, the manifest records what can be read without knowing the adapter that captured it. All of it is optional, and none of it holds secrets.

- A runtime's `environment`: the `toolchains` and `package_managers` it needs, with versions and the project files that pin them; its container `images`, with digests and whether the archive holds them; and `dependencies`, `lockfile` if a restore fetches them from their registries, `offline` if the archive holds them.
- A database's or storage's `engine`: the `name` and `version` of the server, such as `postgresql` `17.2`.
- `bindings`: the variables through which a runtime reaches a database or storage, such as `DATABASE_URL`, without their values.
- `secrets`: the variables of the secret files, by `name` and `file`, without their values, each with the `class` that says where a restore takes its value: `binding`, the address of a service, which a binding must name; `external`, a credential for something outside the project; `data`, a key the data was written with; `generated`, a secret the application can have anew; `setting`, a value that is not secret. A file kept whole has one `external` entry without a name.

```yaml
resources:
  - id: runtime:main
    environment:
      images:
        - service: db
          reference: postgres:17-alpine
          digest: postgres@sha256:…
          included: false
      dependencies: lockfile
  - id: database:main
    engine:
      name: postgresql
      version: "17.2"
bindings:
  - consumer: runtime:main
    variable: DATABASE_URL
    service: database:main
    database: app
secrets:
  - name: DATABASE_URL
    file: .env
    class: binding
  - name: STRIPE_SECRET_KEY
    file: .env
    class: external
```

`runtime.compose` records its images, `runtime.recipe` its toolchains and package managers, and `db.postgresql`, `db.mysql`, `db.mariadb` and `db.sqlite` their engines. The current binary writes no `bindings` or `secrets`; a reader validates them when present.

### Writing

The archive is written to a temporary file in the target directory, synced, and published with a hard link, which fails if the target exists. An existing archive is never replaced. On any error the temporary file is removed.

The writer cannot decrypt what it wrote, since it holds only recipients. Before publishing, it reads the synced file back and compares its SHA-256 with the hash of the ciphertext it produced, so a disk or filesystem that changed the bytes leaves no archive (`archive.corrupt`).

Go's `archive/tar` reader returns `../` paths, absolute paths, links to host paths, devices, and duplicate names without error. slopack validates every header itself before writing anything.

Layout:

```text
RESTORE.md.part-000000
AGENTS.md.part-000000
resources/<namespace>/<file>.part-NNNNNN   # one namespace per resource, assigned by slopack
checks/<file>.part-NNNNNN
manifest.yaml                              # the only entry without parts
manifest.sig                               # only in a signed archive, always last
```

## Reading

A reader must not trust any content until the whole stream has been read:

1. Decrypt, decompress, and unpack each entry into a private staging directory (directory mode 0700, files 0600), joining parts and applying the limits below.
2. After the last entry, require a clean end of every layer: at most 10 KiB of zero padding after the tar end marker, nothing after the zstd stream, and a clean end of the age stream. The last is when truncation and tampering are detected.
3. Parse `manifest.yaml` and require that the set of artifacts exactly matches the manifest: same paths, sizes, and SHA-256 hashes, nothing missing, nothing extra. For trees with payload version 2, also check the [file inventory](#file-inventories). A `manifest.sig` in a format 1 archive is invalid.
4. If the archive is signed, check the signature against the manifest's bytes, and check its key against the signers the user trusts (see [threat-model.md](threat-model.md#someone-who-claims-to-have-made-an-archive)). A signature that does not match, or a missing or untrusted one when a signature is required, stops the reader here.

Only after step 4 may slopack publish files, start containers, or change user resources. Until then, staged data is deleted on failure. This is verify level L1 (integrity).

The total size is only known from the manifest, which comes last, so free space is checked while extracting rather than up front.

## Extraction limits

Defaults. Raising a limit requires an explicit option; no limit can be disabled.

| Limit | Default |
|---|---|
| Entries in the tar layer | 100,000 |
| Total unpacked size | 100 GiB |
| Free space kept on the staging filesystem | 1 GiB |
| Expansion ratio (unpacked to compressed bytes), checked after the first 256 MiB | 1,000:1 |
| `manifest.yaml` | 16 MiB |
| `manifest.sig` | 16 KiB |
| `RESTORE.md`, `AGENTS.md` | 1 MiB each |
| zstd window | 8 MiB |
| Part | 16 MiB |
| Entry name | 512 bytes, components 128 bytes |

The expansion ratio stops archive bombs early. In the spike, 8 GiB of zeros packed into 0.9 MiB, about 9,000:1. Real data with long runs of zeros, such as preallocated database files in a volume, can legitimately exceed 1,000:1, so the limit can be raised explicitly. The total size limit and the free space reserve bound the damage either way.

## File inventories

At `payload_version: 2`, each `source.filesystem`, `secrets.files` and `storage.docker-volume` resource has two artifacts. The manifest lists its tar and `inventory-v1.jsonl` under the same resource namespace. Both are encrypted. The outer `format_version` stays at 2.

The inventory contains one compact UTF-8 JSON object per tar entry, in tar order, each terminated by LF. The canonical representation uses Go's `encoding/json.Marshal` on these fields in order.

- `path` is the relative path with forward slashes and no final slash. The volume root is `.`.
- `type` is `file`, `directory`, `symlink` or `hardlink`.
- `size` is the payload size in bytes, zero for directories and links.
- `sha256` is the lowercase hexadecimal SHA-256 digest of a regular file, including an empty file. Other entries omit it.
- `link` gives the link target for links. Other entries omit it.

The inventory is limited to 1,000,000 entries, 128 MiB total and 256 KiB per line including LF. Capture hashes file bytes as they enter the tar and checks the paths against the capture list. During integrity verification and restore planning the reader reconstructs the inventory from the tar stream and compares its digest with that of the archived inventory. Mismatches fail with `archive.invalid`.

An applied restore or sandbox verification reads back the project before runtime preparation and each volume through the read-only helper before application startup. The comparison covers paths, types, sizes, file contents and link targets. It excludes Git metadata and Slopack's state directory. Permissions, owners and timestamps are outside this comparison. The `file_checks` array reports `resource`, `expected`, `matched`, `missing`, `changed` and `extra` counts, including directories and links. Any difference stops startup with `restore.files_mismatch`. A version 1 tree remains readable with `verify.no_file_inventory` and only the artifact-level check.

## File trees

`source.filesystem` and `secrets.files` store files in `files.tar`, an uncompressed PAX tar inside the archive's own tar. It holds regular files and directories only, with relative paths, permission bits, and file modification times. Ownership, setuid, setgid and sticky bits are not kept. Symbolic links, pipes, sockets, devices and project names containing literal backslashes stop the capture. Ordinary file extraction also excludes case variants of names in the secret tree, including for legacy archives.

Windows keeps no permission bits, so a tree captured there records derived ones: 0644 for files and 0755 for directories, without group and other bits when the access list allows only the current user and the system, and without write bits when the file is read-only. Secret files (`secrets.files`) are always recorded as 0600. A file the Git index records as executable (mode 100755) gets an executable bit for each read bit, 0755 or 0700; other executable bits are lost, and both the snapshot and a restore on Linux or macOS warn with `snapshot.modes_derived`; RESTORE.md says the same. Restoring on Windows gives such private entries that access list and drops the other bits.

Restoring a tree never replaces a file and writes nothing outside the target, even through a symbolic link already in the target. Directories may already exist, so the two trees can share them. A file that already exists stops the restore with `platform.file_exists`; an entry that is not a regular file or directory, or that needs a directory where a file is, with `platform.invalid_tree`.

`source.filesystem` captures the whole project directory except:

- always: `.git`, which belongs to `source.git`; slopack archives, including one being written into the project; the `.slopack/` state directory; and paths captured by the secret, SQLite and PostgreSQL adapters, including SQLite sidecar files and PostgreSQL data directories in project bind mounts;
- `source.exclude` patterns;
- by default, dependencies and caches a project installs or builds again: `.gradle`, `.mypy_cache`, `.next`, `.nuxt`, `.parcel-cache`, `.pytest_cache`, `.ruff_cache`, `.terraform`, `.tox`, `.turbo`, `.venv`, `__pycache__`, `node_modules`.

A pattern without a slash matches a name at any depth; one with a slash matches the path from the project root, in the syntax of Go's `path.Match`. `source.include` patterns bring back what the default list drops, unless `source.exclude` drops it too: `include: [node_modules]` with `exclude: [node_modules/.cache]` keeps the dependencies without their cache. An excluded directory is left out whole, so `include` cannot bring back a file inside a directory that is still excluded.

Git status and `.gitignore` do not filter the worktree. A symlink pointing to the project root resolves before discovery. `source.required` names exact paths that must be present after filtering. A missing path blocks capture with `source.required_missing`.

What the default list drops is reported as the warning `source.excluded_by_default`. The compose files the snapshot runs with (see [compatibility.md](compatibility.md#which-compose-files)) must stay in the source: excluding one, or a directory above it, is the blocker `source.required_excluded`.

## Git repository

`source.git` captures a repository whose root is the project directory. Its artifacts:

- `repo.bundle`: a Git bundle of the local branches, the tags, the stash, and HEAD, with every object they and the older stash entries reach. A repository without commits has no bundle.
- `staged.patch`: the staged changes, as `git diff --cached --binary` against HEAD, so it holds new, changed, deleted and binary files and mode changes. It is empty when nothing is staged.

The adapter metadata records the object format, the branch HEAD points to or the commit of a detached HEAD, the remotes, and the stash entries, oldest first, each with its commit and the message `git stash list` shows. A restore writes the stash reflog from them, so every entry comes back in order. Payload version 1 recorded no stash entries and kept only the latest; its archives restore that one. A remote keeps its first URL without credentials: an http or https URL loses its user, password, query and fragment; an ssh URL keeps its user but not a password. Other URLs, such as local paths, are dropped with the warning `git.remote_dropped`. Nothing else of `.git` is kept: not `.git/config`, hooks, credential helpers, remote-tracking branches, or reflogs other than the stash's.

Unstaged changes and untracked files are in the worktree that `source.filesystem` captures. A restore runs `git init`, adds the bundle's objects and refs without fetching, sets HEAD, loads its tree into the index, and applies the staged patch to the index only. The worktree comes from `source.filesystem`, so `git status` in the target shows the same staged, unstaged, deleted and untracked files as in the project. A restore fails with `platform.file_exists` if the target already has `.git`.

A snapshot is blocked with `git.unsupported_state` if a restore could not reproduce the repository: see [error-codes.md](error-codes.md#git-source). A project inside another repository, or a machine without git, gets a snapshot of the files only, with a warning.

## Docker Compose

`runtime.compose` stores the effective configuration, `config.json`, the output of `docker compose config --format json`. It holds interpolated values and `env_file` contents, so it is marked sensitive. The adapter metadata records the compose files, relative to the project; `profiles` and `env_files`, the profiles and env files passed to docker compose, if any; and the image of each service:

- `service`, and `ref`, the service's `image:`; a service that only builds its image has no `ref`, because Compose names that image after the project;
- `id`, the image of the service's container, or else the image `ref` names on the machine; none if neither is there;
- `digests`, the registry references Docker knows for the image, and `platform`, its `os/architecture`;
- `artifact`, in a snapshot taken with `--offline`: `images/<hex>.tar`, the output of `docker save` for the image ID, where `<hex>` is the ID without `sha256:`. Services with the same image share one artifact. `docker save` by ID keeps no names.

Payload version 1 recorded no images, and version 2 no profiles or env files; their archives restore as before. A restore runs docker compose with the recorded files, profiles, and env files, and, when a plain `docker compose up` in the restored project would run something else, says how to start it with the warning `compose.start_command`. Before the target is written, a restore checks every image: it must be for the platform of the Docker engine here, and present, or saved in the archive. A name that stands for another image here blocks the restore if the archive holds the image, and only warns if it does not. After `prepare_runtime`, and before any service starts, the restore loads the saved images that are not here and tags each image with the name the restored project looks it up by, `ref` or `<project>-<service>`. It never replaces a name, and never removes images, even after a failure.

## Recipes

`runtime.recipe` stores `recipe.yaml`, the recipe the snapshot used, byte for byte, and, in a snapshot taken with `--offline`, `dependencies.tar`, marked sensitive: the package manager's cache or vendored modules, as a PAX tar of directories, regular files, and symbolic links whose targets stay inside it. The adapter metadata records what a restore runs, so a newer slopack with other recipes restores the same way:

- `recipe`, `revision`, `origin` (`builtin`, `user`, or `project`), and `sha256`, the hash of `recipe.yaml`;
- `dir`, the application's directory in the project, if it is not the root;
- `tools`, the toolchains and package managers mise installs, as `tool@version`;
- `install`, `build`, and `start`: commands, each `run`, a list of arguments, and `env`;
- `health`: `port`, `port_env`, the variable that passes the port to the application, and either `http`, a path, or `command`;
- `static`, the directory of a static site's files, and `offline`, whether `dependencies.tar` is there;
- `cache`, the directory of the project a restore puts the dependencies into, such as `.yarn/cache`, for package managers that read them after the install; without it, they go into `.slopack/dependencies/` of the target;
- `platform`, the `os/arch` the dependencies were fetched for, such as `darwin/arm64`, if they may hold native code; a restore on another one is blocked.

The runtime's `environment` repeats the toolchains and package managers with their versions and lock files. A restore runs the commands of the metadata, not those of `recipe.yaml`, which is kept to show where they came from, and checks every path against the project before anything runs.

## SQLite

`db.sqlite` stores one artifact, `database.sqlite`, marked sensitive: the output of SQLite's online backup, checked with `PRAGMA integrity_check`. The adapter metadata records `path`, the database file relative to the project, and the resource's `engine` the version of the `sqlite3` that made the copy. A restore writes the artifact to `path`.

## PostgreSQL

`db.postgresql` stores one artifact per database, `databases/<name>.dump`, the output of `pg_dump -Fc`. The adapter metadata, at `payload_version` 2, describes the server, never its data or passwords:

- `service`, `user`, and `database`, the database slopack connects to, `postgres` unless configured;
- `server_version_num`, and `libc`, the C library of the service, such as `musl 1.2.6` or `glibc 2.41`, or none if `ldd` could not tell;
- `databases`: `name`, `owner`, `encoding`, `provider` (`libc`, `icu`, or `builtin`), `collate`, `ctype`, `locale` for ICU and builtin, the `extensions` with their versions, and `artifact`;
- `roles`: the name, the attributes `login`, `createdb`, `createrole`, `replication`, `bypassrls`, `noinherit`, the `connection_limit`, and `password` if the role has one, without the hash;
- `memberships`: `role`, `member`, and the options `admin`, `noinherit`, `noset`;
- `passwords`: for each role, the variable of the service's environment that holds its password.

Payload version 1 captured one database, as `database.dump`, and recorded `database` with its `encoding`, `collate`, and `ctype`; its archives restore as a server with that one database and no roles.

## MySQL and MariaDB

`db.mysql` and `db.mariadb` use payload version 1. Each server has one sensitive `server.sql` artifact covering all application schemas, views, triggers, routines and events. System schemas `mysql`, `sys`, `information_schema` and `performance_schema` are excluded. The manifest binds the dump digest to the engine and artifact. Capture and import check for each schema section and the native completion marker.

Metadata records the service, engine, server version, table name case setting, data directory, schema names and defaults, SQL check schema, lock mode, SHA-256 of the sorted object catalog and dump, and supported accounts with structured grants and password variable names. Account metadata contains no password values or authentication hashes. The SQL, worktree and secret files can contain private data. The catalog describes object identities and storage engines. It does not hash individual rows.

## Docker volumes

`storage.docker-volume` stores a named volume in `volume.tar`, an uncompressed PAX tar inside the archive's own tar. The adapter metadata records the volume's key in the compose file, such as `uploads`; the Docker name is derived again at restore, from the restored project.

The tar starts with the directory `.`, the volume's root, and lists every directory before its entries. It holds directories, regular files, symbolic links, and hard links to a regular file earlier in the tar, each with a clean relative path, its numeric owner and group, its permission and sticky bits, and its modification time. A symbolic link keeps its target as written, even one outside the volume. User and group names, extended attributes, ACLs, and setuid and setgid bits are not kept; a restored symbolic link gets the time of the restore.

The helper compares its traversal against an independent list of paths. A missing or unexpected path stops the copy. The receiving adapter requires two complete zero blocks at the end of the stream and rejects trailing data before accepting the repacked volume.

The helper writes two entry types of its own, which never reach the archive: `s` for a socket, and `C` after a file that changed while it was read. slopack reads the helper's tar as untrusted, since a process in the volume shapes its names, and rewrites it before anything is stored. It drops pipes, sockets and devices with the warning `volume.special_files`, clears setuid and setgid bits with `volume.setid_removed`, and turns `C` marks into the warning `volume.changed_while_read`. Anything else, such as a path outside the volume, a name twice, an entry before its directory, or a hard link to nothing, stops the capture with `volume.invalid_stream`.

A restore creates the volume, and fails with `volume.exists` if it already exists. The helper then extracts the tar into it: it requires the volume to be empty, refuses entries of other types, creates every path through a root that no symbolic link can leave, and never replaces an entry.

## Files beside an archive

Two files may sit beside `app.slopack`. Neither is encrypted, and neither is needed to restore it.

- **`app.slopack.sig`**, written by `snapshot --detached-signature`: an armored SSHSIG of the encrypted file in the namespace `slopack-file@getslopack.dev`. Anyone can check it without decrypting, at the cost of telling them who signed. `verify` checks it, if it is there, before it decrypts the archive.
- **`app.slopack.att`**, the archive's attestations, one per line, each a [DSSE](https://github.com/secure-systems-lab/dsse/blob/master/envelope.md) envelope as compact JSON. A new attestation is appended; the others are never rewritten. The envelope's payload type is `application/vnd.in-toto+json`, its payload an [in-toto Statement v1](https://github.com/in-toto/attestation/blob/main/spec/v1/statement.md) with the predicate type `https://getslopack.dev/attestation/verify/v1`, and each signature a binary SSHSIG, base64-encoded, over DSSE's pre-authentication encoding in the namespace `slopack-attestation@getslopack.dev`, with the key's SHA-256 fingerprint as `keyid`.

The statement's subjects are `manifest.yaml`, with the SHA-256 of the manifest's bytes, and the archive file by its base name, with the SHA-256 of the encrypted file. An attestation applies to an archive whose manifest it names, even if the file was encrypted again. The predicate:

```json
{
  "snapshot_id": "…",
  "level": "application",
  "slopack": "0.4.0",
  "platform": {"os": "linux", "arch": "amd64"},
  "target": "local",
  "started_at": "2026-12-15T10:00:00Z",
  "finished_at": "2026-12-15T10:03:12Z",
  "checks": [
    {"check": "integrity", "result": "passed"},
    {"check": "start runtime:main", "result": "passed"},
    {"check": "http GET app:8080", "result": "passed"},
    {"check": "exec app", "result": "passed"}
  ],
  "not_verified": []
}
```

`level` is the level the check reached, `checks` are the checks of the report in order, and `not_verified` the resources it could not verify. An application check is named by its type and where it runs, without its command, query, or request path: the file is not encrypted, and those come from inside the archive.

A reader limits `.att` to 64 MiB and one envelope to 1 MiB, and `.sig` to 16 KiB.

## Versioning

The archive's `format_version` lives in `manifest.yaml`. Because the manifest is last and encrypted, a reader learns the format version only after a full authenticated read. A reader that does not support the version stops without publishing anything and reports which slopack version it needs. Which versions are read and what counts as a breaking change is in [compatibility.md](compatibility.md#format-versions).
