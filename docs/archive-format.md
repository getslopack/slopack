# Archive format

**Status:** draft from the archive spike. Nothing here is implemented yet, and the format may change before the first release. Once released, this document is the contract a third-party reader can implement without slopack's source.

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

age itself recommends that new systems support only native post-quantum keys. Users generate a key with `age-keygen`, which creates a post-quantum key by default. A post-quantum public key is about 1,960 characters, so recipients are best passed in a recipients file rather than as a command-line value.

Passphrase archives use scrypt with work factor 2^18 (about one second on a modern machine). The passphrase is read only from a terminal without echo.

age authenticates the payload in 64 KiB chunks and detects truncation only at the final chunk. A reader therefore receives plaintext from a damaged or truncated file before the error: in the spike, a file cut in half delivered 511 MiB, and a file missing its last 1,000 bytes delivered 1,023 of 1,024 MiB. See [Reading](#reading) for what follows from this.

## Compression

Library: `github.com/klauspost/compress/zstd`.

Writers use a window of at most 8 MiB. Readers reject frames that declare a larger window. This bounds decoder memory regardless of the archive. In the spike, a 128 MiB-window stream was rejected with `window size exceeded` before any data was delivered.

## Tar layer

- PAX format. A PAX record set is at most 1 MiB, which Go's `archive/tar` enforces.
- **Regular files only.** Directories are implied by paths. Symlinks, hardlinks, devices, FIFOs, and sparse entries are rejected in this layer. Payloads that need them, such as a worktree or a volume, carry their own inner tar inside a regular file, with the rules described in the extraction policy.
- **Names are assigned by slopack**, never taken from user input. A name is `/`-separated, relative, at most 512 bytes, and each component matches `[A-Za-z0-9][A-Za-z0-9._-]{0,127}`. A name must not repeat, including case-insensitively.
- **`manifest.yaml` is the last entry.** Payload hashes and sizes are computed while writing, so the manifest can describe every earlier entry.

Go's `archive/tar` reader returns `../` paths, absolute paths, links to host paths, devices, and duplicate names without error. slopack validates every header itself before writing anything.

Layout:

```text
RESTORE.md
AGENTS.md
resources/<namespace>/<file>   # one namespace per resource, assigned by slopack
checks/<file>
manifest.yaml                  # always last
```

## Reading

A reader must not trust any content until the whole stream has been read:

1. Decrypt, decompress, and unpack each entry into a private staging directory (directory mode 0700, files 0600), applying the limits below.
2. After the last entry, require a clean end of the age stream. This is when truncation and tampering are detected.
3. Parse `manifest.yaml` and require that the set of entries exactly matches the manifest: same names, sizes, and SHA-256 hashes, nothing missing, nothing extra.

Only after step 3 may slopack publish files, start containers, or change user resources. Until then, staged data is deleted on failure. This is verify level L1 (integrity).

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
| `RESTORE.md`, `AGENTS.md` | 1 MiB each |
| zstd window | 8 MiB |
| Entry name | 512 bytes, components 128 bytes |

The expansion ratio stops archive bombs early. In the spike, 8 GiB of zeros packed into 0.9 MiB, about 9,000:1. Real data with long runs of zeros, such as preallocated database files in a volume, can legitimately exceed 1,000:1, so the limit can be raised explicitly. The total size limit and the free space reserve bound the damage either way.

## Versioning

The archive's `format_version` lives in `manifest.yaml`. Because the manifest is last and encrypted, a reader learns the format version only after a full authenticated read. A reader that does not support the version stops without publishing anything and reports which slopack version it needs. Which versions are read and what counts as a breaking change is in [compatibility.md](compatibility.md#format-versions).
