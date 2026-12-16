# Adapters

**Status:** draft. The contracts change as adapters are built.

An adapter teaches slopack a new trick: how to handle one kind of resource: a database engine, a runtime, a storage type, a source. The core plans and runs operations; adapters do the resource-specific work behind interfaces in `internal/contracts`.

## Identity

Every adapter implements `contracts.Adapter` and returns an `AdapterDescriptor`:

| Field | Meaning |
|---|---|
| `ID` | Stable identifier, for example `db.postgresql` or `runtime.compose`. Never reused for a different adapter. |
| `Version` | Adapter version. |
| `Kind` | The resource kind the adapter handles, for example `database`. |
| `PayloadVersion` | Version of the payload format the adapter writes, starting at 1. Independent of the archive `format_version`. |
| `Capabilities` | Phases the adapter takes part in, and features such as `logical_dump`. |

## Phases and interfaces

The core defines the phases. An adapter declares the phases it takes part in and implements the matching interface. It implements nothing else: no stub methods for phases it does not support.

| Phase | Interface |
|---|---|
| `discover` | `Discoverer` |
| `preflight` (restore) | `RestoreChecker` |
| `plan` | `Planner` |
| `quiesce`, `resume` | `Quiescer` |
| `capture` | `Capturer` |
| `prepare_runtime` | `RuntimePreparer` |
| `start_app` | `RuntimeController` |
| `import_data` | `Restorer` |
| `check` | `Verifier` |
| `cleanup` | `Cleaner` |

`pack` and `extract` are run by the core, and an adapter cannot declare them. A snapshot's `preflight` is the core's too; an adapter that declares `preflight` takes part only in a restore's.

A restore runs the phases in this order: `preflight`, before the target is written and in a dry run too, where an adapter returns issues, such as a missing image, whose codes say whether they block the restore or only warn; `extract`; `import_data` for `source` and `secrets` resources, so the project files, such as `compose.yaml`, are in the target; `prepare_runtime`, where a runtime checks that the target is safe to create; `import_data` for the other resources; `start_app` and `check` only when the application is started, by `restore --start` or by `verify --level boot` and `application`, which run these phases in a sandbox, and at the `application` level give each `check` step the application checks of its resource in `VerifyInput.Checks`, expecting a result for each in `CheckResult.Checks`; `cleanup`, which runs even after a failure or cancellation.

A runtime does not know which services a restore needs. A database adapter starts its own service through `RestoreInput.Runtime`, the runtime it depends on, and the runtime stops what was started in `cleanup`. A runtime's `cleanup` must not touch services it did not create: if `prepare_runtime` failed, the project name may belong to another project.

A `source` adapter of project files may also implement two interfaces outside the phases. `PathLister` says which of the given paths a snapshot would capture, so that `inspect` and `snapshot` can name the files that say what the project is for. `FileExtractor` writes the captured files under the given paths into a directory, for `slopack extract`, after the core has checked the archive; it writes nothing else of the resource.

`RuntimeController` embeds `CommandExecutor`, which database adapters use to run their tools inside a service, for example `pg_dump`. Command arguments must not contain secrets: values go in `ServiceCommand.Env`, which reaches the service through the environment.

An adapter stores the options it needs for a restore in its resource's `adapter_metadata`, and the composition root builds the restoring adapter from them, for example with `postgresql.ForRestore`. The target machine needs no `.slopack.yaml`.

Registration fails if an adapter declares a phase without implementing its interface, or implements an interface without declaring its phase.

## Rules

- `Discover` and `Plan` are read-only.
- Every method takes a `context.Context` and honors cancellation.
- Errors are `*domain.Error` with a stable code. Messages never contain secret values.
- Payload files go through `ArtifactWriter` and `ArtifactReader`. The core decides where they live in the archive; the adapter names files relative to its resource namespace and marks sensitive ones.
- An adapter does not encrypt or compress the archive and does not import another adapter.
- A runtime returns its `Environment` from `Capture`, and a database or storage served by a server returns its `Engine`. Unlike `Metadata`, every adapter can read them from the manifest, so they hold what other adapters need, such as toolchain versions, image digests, and engine versions.
- If some systems cannot hold what it captured, `Capture` says so in `CaptureResult.Platforms`. An adapter that captures files passes their paths to `platform.PortabilityLimits`.
- What a snapshot leaves out goes in `Warnings` of `DiscoveryResult` or `CaptureResult`. What the user must restore by hand, such as data outside the project, goes in `DiscoveryResult.NotCaptured`: each becomes a manual action, and the snapshot is partial. Discovery reports both, so a dry run and `inspect` show them.
- If configuration resolves an error, its `ConfigFragment` holds the `.slopack.yaml` to add, without secret values. `Resource.Summary` of a discovered resource describes it for people, such as the names of the services.

## Registration

Adapters are compiled into the binary and registered in one composition root:

```go
r := registry.New()
if err := r.Register(postgresql.New()); err != nil {
	return err
}
```

A resource names its adapter explicitly (`AdapterID`). `Registry.ForResource` resolves it and checks the kind. `Registry.Select` picks an adapter by kind and features during discovery; if several adapters match, it returns `registry.ambiguous_adapter` instead of guessing.

## Error codes

Registry and planning codes, and the rules for adding adapter codes, are in [error-codes.md](error-codes.md).

## Imports

`internal/architecture_test.go` enforces these rules on production code:

- An adapter imports only `internal/domain`, `internal/contracts`, `internal/policy`, `internal/platform`, and `internal/yamlstrict`, and never another adapter.
- Only the composition root, `cmd/slopack`, imports adapters.
- Outside adapters, the only third-party modules allowed are the YAML, age, and zstd libraries. Provider SDKs, such as Docker or PostgreSQL clients, stay inside adapters.

Tests may import anything, including the fakes and the contract suite.

## Contract tests

Every adapter runs the shared suite in `internal/contracts/contracttest`:

```go
func TestContract(t *testing.T) {
	contracttest.Run(t, contracttest.Case{
		New:   func(*testing.T) contracts.Adapter { return newWithData() },
		Empty: func(*testing.T) contracts.Adapter { return newEmpty() },
	})
}
```

`New` returns an adapter with something to capture, and `Empty` returns one to restore into. The suite checks the phases the adapter implements and skips the rest:

- The descriptor registers.
- Discovery and planning leave the project directory unchanged. Discovered resources are valid and name this adapter, and the plan uses only declared phases.
- Every method, including the `RuntimeController` methods, returns `context.Canceled` when its context is canceled.
- Capture closes every artifact and uses names that follow the archive naming rules. What it writes restores into the empty adapter and passes `Verify`.
- Restore without its artifacts fails with a `*domain.Error`.
- Resume accepts a copy of the quiesce token, as it would after reading it back from the journal.
- Cleanup can run twice.

`internal/adapters/fake` has an in-memory runtime and database that run the core without Docker. They are never registered in the binary.

## Example: adding a database adapter

`internal/adapters/database/kvdir` is a complete adapter for a toy database, a directory with one file per key. Its payload has nothing in common with PostgreSQL's: an `index.json` and one artifact per value, `payload_version` 2. Nothing in the core knows about it. It is not compiled into the binary, which `internal/architecture_test.go` checks. Adding an adapter takes these steps:

1. **Describe it.** Pick a stable ID and declare the phases it takes part in. `db.kvdir` declares `discover`, `capture`, `import_data`, and `check`, and implements exactly `Discoverer`, `Capturer`, `Restorer`, and `Verifier`.

   ```go
   caps, _ := domain.NewCapabilities([]domain.Phase{
   	domain.PhaseDiscover, domain.PhaseCapture, domain.PhaseImportData, domain.PhaseCheck,
   }, nil)
   return contracts.AdapterDescriptor{ID: "db.kvdir", Version: "0.1.0", Kind: domain.KindDatabase, PayloadVersion: 2, Capabilities: caps}
   ```

2. **Capture** writes artifacts with names relative to the resource's namespace, marking values sensitive, and returns metadata for the restore:

   ```go
   for _, key := range keys {
   	copyTo(out, "values/"+key, filepath.Join(k.opt.Dir, key)) // out.Create(name, true)
   }
   write(out, "index.json", index)                             // out.Create(name, false)
   return contracts.CaptureResult{Metadata: Metadata{Keys: len(keys)}}, nil
   ```

   The core places them under `resources/database-cache/`, hashes them into the manifest, and stores the metadata as `adapter_metadata`.

3. **Restore** reads the same names back and treats them as untrusted, since an archive may come from someone else: it checks the index against `in.DecodeMetadata`, refuses keys that are not plain names, and never writes into a directory that already holds data (`kvdir.target_not_empty`, a blocker).

4. **Codes.** Give every expected failure a code `<adapter>.<reason>`, add it with its severity to `internal/reporting/codes.go` and to [error-codes.md](error-codes.md), and test that it is documented, as `kvdir_test.go` does.

5. **Tests.** Run the contract suite; it captures from `New`, restores into `Empty`, and calls `Restored` to compare:

   ```go
   contracttest.Run(t, contracttest.Case{
   	New:      func(t *testing.T) contracts.Adapter { return adapter(t, src) },
   	Empty:    func(t *testing.T) contracts.Adapter { restored = filepath.Join(t.TempDir(), "kv"); return adapter(t, restored) },
   	Restored: func(t *testing.T, _ contracts.Adapter, _ domain.Resource) { /* compare the keys */ },
   })
   ```

6. **Wire it** in `cmd/slopack/wiring.go`: build it from `.slopack.yaml` for a snapshot, and from the resource's `adapter_metadata` for a restore.

`TestAnotherDatabaseAdapter` in `internal/application` runs `db.kvdir` next to another database adapter through snapshot, verify, and restore with a real archive.
