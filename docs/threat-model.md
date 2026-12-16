# Threat model

**Status:** draft. An honest list of what slopack protects against today and what it does not.

## What slopack protects

- **Archive contents at rest.** Source, secrets, database dumps, and volumes, once they are in an archive.
- **The machine that runs slopack.** It must not be harmed by reading an archive, whoever made it.
- **The user's existing projects and Docker resources.** An operation must not overwrite, attach to, or delete them.
- **Secrets during an operation.** They must not reach logs, reports, process arguments, or files with loose permissions.

## Trust levels

| Input | Trusted? | What slopack does with it |
|---|---|---|
| The project being snapshotted | Yes, by the user who runs slopack | Reads files and talks to its containers. |
| An archive the user made, or got from someone they trust | Yes, after integrity checks | Can be restored. A restore runs the project's database services to load their dumps. |
| Any other archive | No | Verify it only. Restoring it runs its database services, from images it may carry, so do it only in a disposable VM. |
| `RESTORE.md`, `AGENTS.md`, and restored code and docs | No, even in a trusted archive | Treated as data. slopack never follows instructions in them. |
| Images named by the project | As trusted as the project | slopack never pulls or builds them. A restore loads the images the archive carries and runs only the database services from them. |

A successful decryption makes an archive authentic to the key holder, not safe. Every reader check runs on every archive.

## Attackers and defenses

### Someone who gets the archive file

They see only the age header: the file is encrypted with post-quantum recipients (ML-KEM-768 with X25519) or a scrypt passphrase. Classic X25519 and SSH recipients are rejected, because archives are meant to be kept for a long time and must stay confidential against a future quantum attacker. Details are in [archive-format.md](archive-format.md).

Not covered: someone who has the identity file or the passphrase. Losing either one makes the archive unrecoverable.

Given no key, `snapshot` encrypts to the user's key, `~/.config/slopack/key.agekey` (or `$XDG_CONFIG_HOME/slopack`), and creates it if it is missing, readable only by the user, and with the `key.created` warning that says where it is. The key is not encrypted on disk: anyone who can read the user's files can open the user's archives. An archive kept on the same machine as that key is lost with it, which is why the warning asks for a copy elsewhere.

### Someone who crafts a malicious archive

This means someone who can make the user open an archive, including one encrypted to the user's own public key, which is public.

- **Path tricks.** The tar layer allows only regular files with names slopack itself would write. Absolute paths, `..`, links, devices, and duplicate entries are rejected.
- **Resource exhaustion.** The zstd window is capped at 8 MiB. The number of entries, total size, compression ratio, and manifest size are limited, and free disk space is checked.
- **Parser attacks.** YAML is parsed strictly, with size limits and without anchors or aliases.
- **File trees inside the archive.** `files.tar` of the source and secrets is checked again while it is restored: only regular files and directories with clean relative paths, written through an `os.Root` so that a symbolic link in the target cannot redirect them. Setuid, setgid, and sticky bits are dropped. A duplicate file, or a file where a directory is needed, stops the restore.
- **Adapter payloads.** An adapter reads its own artifacts as untrusted input: names that become paths are validated, and metadata is decoded strictly.
- **Git repositories.** A restore builds a new repository with `git init` and no hook templates; it never copies `.git/config` or hooks from the archive and never fetches. Refs outside local branches, tags and the stash, and remote URLs other than http, https, ssh and git without credentials, stop the restore. git runs without system or global config, with hooks and fsmonitor disabled, both at capture and at restore.
- **Premature use.** Everything goes into a private staging directory (mode 0700) and stays there until the whole stream is read, authenticated, and checked against the manifest. Nothing is published, run, or imported before that.

The limits are listed in [archive-format.md](archive-format.md). A damaged or truncated archive, or one encrypted to other keys, stops a restore before the target directory is created; the tests are `TestMaliciousArchives` and `TestDamagedArchive` in `internal/archive`, `TestExtractTree*` in `internal/platform`, and `TestDamagedArchiveChangesNothing` in `internal/application`.

### Someone who claims to have made an archive

age does not authenticate the sender: anyone who knows a recipient's public key can make an archive for them. `snapshot --sign` signs the manifest, which holds the hash of every artifact, with an SSH key through `ssh-keygen -Y sign`, so the key stays in ssh-agent, on a hardware key, or in its file. `verify` and `restore` check the signature in Go and report who signed: a key in the allowed signers file (`~/.config/slopack/allowed_signers` or `--allowed-signers`, in Git's format, with `namespaces`, `valid-after`, and `valid-before`), or a key of a GitHub user given with `--signer github:<user>`, fetched from GitHub only then. An archive whose signature does not match is refused before anything is written. An unsigned archive, or one signed by an unknown key, is reported, and refused with `--require-signature` or `SLOPACK_REQUIRE_SIGNATURE=1`.

What a signature does not prove:

- Who sent the file. A recipient who decrypted an archive can encrypt it again to someone else, and the signature stays valid.
- When it was signed. `valid-after` and `valid-before` are compared with the manifest's `created_at`, which the signer writes, so a stolen key can sign with an earlier date. Remove a stolen key from the allowed signers file; slopack does not revoke keys or timestamp signatures.
- That the archive is safe. A trusted signer can still make a mistake or be compromised; every reader check runs on a signed archive too.

`--require-signature` is a flag and an environment variable, not part of `.slopack.yaml`, because that file comes inside the archive being checked.

`snapshot --detached-signature` also signs the encrypted file into `app.slopack.sig`, which anyone can check without decrypting: it tells whoever has the file who signed it. `verify` refuses an archive whose detached signature does not hold, before it decrypts it.

An attestation, written by `verify --attest` or `snapshot --verify`, says that its signer restored the archive in a sandbox and what the checks found, no more: a check that was not run is not in it, and resources that were not verified are listed. It is not encrypted, so it holds no paths, host names, or secrets, and names application checks without their commands, queries, or request paths. `verify` lists the attestations beside an archive with the trust of each signer, as for archives, and reports one whose manifest is not the archive's as `mismatch`, not trusted. Its dates are written by its signer, as an archive's are.

### Malicious code or images in a restored project

A trusted project can still contain hostile dependencies. A restore starts the database services it loads dumps into, in a new Compose project, with the settings of the compose file, and stops them when it is done. It starts the whole application only with `--start`, which the plan shows before it is approved. The snapshot warns about settings that give a service power over the host, such as privileged mode, host namespaces, devices, or the Docker socket (`compose.unsafe`); see [compatibility.md](compatibility.md#supported-subset).

A restore does not isolate the services it starts from the network or the host beyond what the compose file says. `verify --level boot` does, as far as Docker can: it refuses projects with the settings above or with anything outside the project, runs the rest under a random Compose project name with no published ports or fixed container names, at most 1024 processes per service, and only internal networks, which have no route out (`--allow-network` lifts that, and the report says so). After the services are healthy it inspects the containers and networks to confirm this, and it removes the sandbox even if a step fails. `--level application` then runs the checks the archive's config declares, which the plan lists before it is approved: commands and queries inside the project's own services, and HTTP requests from the pinned helper image, which joins the service's network as an unprivileged user with no capabilities, a read-only file system, and small process and memory limits. A project without Docker is verified in one container of a pinned image, with the restored project bind-mounted, as the user's UID, with no capabilities, `no-new-privileges`, no published ports, and at most 1024 processes. It reaches the network only to install the toolchains and, for an archive without `--offline`, the dependencies; it is then moved to an internal network, which slopack checks is its only one, before the build and the start. `--on-host` runs these commands on the host instead, as the user, and the report says so; an attestation is never made of such a run. Docker containers are still not a VM: a kernel or Docker escape is out of reach of these checks. For archives you do not trust, verify and restore in a disposable VM.

### Other local users

- Staging directories are 0700 and secret files are 0600. On Windows, which has no permission bits, they get an access list that is not inherited and allows only the current user and the system.
- Secret values are never passed as process arguments, which other users can read. They go through the environment of the child process.
- Child processes inherit only an allowlist of environment variables: the user's paths and locale, Docker's connection, and the proxy variables, which package managers need behind a proxy.
- A project lock and an operation journal prevent two operations from racing on the same project.

Not covered: a local user with root, with access to the Docker daemon, or in the `docker` group. Such a user can already read everything slopack can.

### Secrets leaking through output

- Logs keep only allowlisted fields.
- Known secret values and credentials in URLs are redacted from messages.
- Raw subprocess output is not shown.

Redacting arbitrary text is best effort: a secret slopack does not know about can still appear in diagnostics. slopack has no telemetry and makes no network calls except in operations that are documented to make them.

## Docker privileges

Access to the Docker daemon is close to root access on the host, especially with rootful Docker. slopack never adds users to the `docker` group and never runs `sudo`. It uses the Docker context the environment selects, through `DOCKER_HOST` or `DOCKER_CONTEXT`, as the `docker` CLI does; it is tested only with a local engine.

Cleanup removes only resources that slopack created, as recorded in its journal and labels. slopack never prunes and never deletes by pattern.

Volumes are copied by a container of the helper image, which sees only the volume. The image is pinned by digest and can be rebuilt from source with the same digest, so a registry cannot substitute another one. The container has no network and only the capabilities to read the volume, or to set owners and modes when it fills a new one. Its stream is untrusted on both sides: at capture, a process in the volume shapes its names, so slopack checks every entry before it stores it; at restore, the helper creates every path inside the volume, which no symbolic link in the stream can leave. See [compatibility.md](compatibility.md#helper-image).

## Side effects of a restored application

An application that starts can still send email, charge cards, or call webhooks. slopack starts the application only when `restore --start` asks for it; otherwise a restore starts only the database services, to load their dumps. A started copy uses the secrets the archive holds, so check `.env` before starting it if the copy must not reach production services.

## Platform limits

- **macOS (Docker Desktop).** Containers run in a VM, and its networking differs from a Linux engine: host access goes through `host.docker.internal`.
- **Linux.** Rootful and rootless Docker differ in what a container escape would give an attacker.
- **Both.** Deleting a file on an SSD or a copy-on-write filesystem does not erase it. slopack removes plaintext staging, but cannot guarantee it is unrecoverable; keep staging on an encrypted disk.
- **Windows.** Private files are protected by access lists, as above. Windows keeps no permission bits, so a snapshot taken there records derived ones, and secret files as 0600. Running Compose and PostgreSQL through Docker Desktop on Windows is not verified yet.
- **Out of scope.** Remote Docker engines.
