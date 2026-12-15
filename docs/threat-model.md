# Threat model

**Status:** draft. An honest list of what slopack protects against today and what it does not. Sandbox isolation for boot and application checks (L3 and L4) is still being evaluated; until that is done, this document promises none.

## What slopack protects

- **Archive contents at rest.** Source, secrets, database dumps, and volumes, once they are in an archive.
- **The machine that runs slopack.** It must not be harmed by reading an archive, whoever made it.
- **The user's existing projects and Docker resources.** An operation must not overwrite, attach to, or delete them.
- **Secrets during an operation.** They must not reach logs, reports, process arguments, or files with loose permissions.

## Trust levels

| Input | Trusted? | What slopack does with it |
|---|---|---|
| The project being snapshotted | Yes, by the user who runs slopack | Reads files and talks to its containers. |
| An archive the user made, or got from someone they trust | Yes, after integrity checks | Can be restored. L3 and L4 can run in the supported Compose subset. |
| Any other archive | No | Integrity (L1) and completeness (L2) checks only. Nothing from it is executed. |
| `RESTORE.md`, `AGENTS.md`, and restored code and docs | No, even in a trusted archive | Treated as data. slopack never follows instructions in them, and the agent skill must say so. |
| Images named by the project | As trusted as the project | Pulled only in operations that allow it. They are never built from archive contents automatically. |

A successful decryption makes an archive authentic to the key holder, not safe. Every reader check runs on every archive.

## Attackers and defenses

### Someone who gets the archive file

They see only the age header: the file is encrypted with post-quantum recipients (ML-KEM-768 with X25519) or a scrypt passphrase. Classic X25519 and SSH recipients are rejected, because archives are meant to be kept for a long time and must stay confidential against a future quantum attacker. Details are in [archive-format.md](archive-format.md).

Not covered: someone who has the identity file or the passphrase. Losing either one makes the archive unrecoverable.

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

### Malicious code or images in a restored project

A trusted project can still contain hostile dependencies. For L3 and L4, slopack is meant to run services in a fresh Compose project with its own volumes and networks, limited CPU, memory, processes, and time, and no published ports. It is also meant to refuse unsafe Compose settings: privileged mode, host namespaces, devices, the Docker socket, and host mounts outside staging. The supported Compose subset is listed in [compatibility.md](compatibility.md).

Docker containers are not a VM. slopack does not claim protection against container escape, and blocking outbound network access is not proven on any backend yet. Until it is, L3 and L4 are blocked wherever isolation cannot be verified. For archives you do not trust, use a disposable VM with a firewall that blocks outbound traffic.

### Other local users

- Staging directories are 0700 and secret files are 0600. On Windows, which has no permission bits, they get an access list that is not inherited and allows only the current user and the system.
- Secret values are never passed as process arguments, which other users can read. They go through the environment of the child process.
- Child processes inherit only an allowlist of environment variables.
- A project lock and an operation journal prevent two operations from racing on the same project.

Not covered: a local user with root, with access to the Docker daemon, or in the `docker` group. Such a user can already read everything slopack can.

### Secrets leaking through output

- Logs keep only allowlisted fields.
- Known secret values and credentials in URLs are redacted from messages.
- Raw subprocess output is not shown.

Redacting arbitrary text is best effort: a secret slopack does not know about can still appear in diagnostics. slopack has no telemetry and makes no network calls except in operations that are documented to make them.

## Docker privileges

Access to the Docker daemon is close to root access on the host, especially with rootful Docker. slopack never adds users to the `docker` group, never runs `sudo`, and works only with a local Docker context. Before any change, it checks which context is in use.

Cleanup removes only resources that slopack created, as recorded in its journal and labels. slopack never prunes and never deletes by pattern.

Volumes are copied by a container of the helper image, which sees only the volume. The image is pinned by digest and can be rebuilt from source with the same digest, so a registry cannot substitute another one. The container has no network and only the capabilities to read the volume, or to set owners and modes when it fills a new one. Its stream is untrusted on both sides: at capture, a process in the volume shapes its names, so slopack checks every entry before it stores it; at restore, the helper creates every path inside the volume, which no symbolic link in the stream can leave. See [compatibility.md](compatibility.md#helper-image).

## Side effects of a restored application

An application that starts can still send email, charge cards, or call webhooks. slopack does not start the application unless `--start` is given or a check needs it, and it never switches production traffic. An application that cannot start safely without external effects does not pass L3 or L4. Do not run L3 or L4 on a production host.

## Platform limits

- **macOS (Docker Desktop).** Containers run in a VM, and its networking differs from a Linux engine: host access goes through `host.docker.internal`. Isolation results from Linux do not carry over.
- **Linux.** Rootful and rootless Docker differ in what a container escape would give an attacker.
- **Both.** Deleting a file on an SSD or a copy-on-write filesystem does not erase it. slopack removes plaintext staging, but cannot guarantee it is unrecoverable; keep staging on an encrypted disk.
- **Windows.** Private files are protected by access lists, as above. Windows keeps no permission bits, so a snapshot taken there records derived ones, and secret files as 0600. Running Compose and PostgreSQL through Docker Desktop on Windows is not verified yet.
- **Out of scope.** Remote Docker contexts.
