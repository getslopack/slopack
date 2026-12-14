# Adapters

**Status:** draft. The contracts change as the first adapters are built. No adapter is implemented yet.

An adapter teaches slopack one way to handle one kind of resource: a database engine, a runtime, a storage type, a source. The core plans and runs operations; adapters do the resource-specific work behind interfaces in `internal/contracts`.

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
| `plan` | `Planner` |
| `quiesce`, `resume` | `Quiescer` |
| `capture` | `Capturer` |
| `prepare_runtime`, `start_app` | `RuntimeController` |
| `import_data` | `Restorer` |
| `check` | `Verifier` |
| `cleanup` | `Cleaner` |

`preflight`, `pack`, and `extract` are run by the core, and an adapter cannot declare them.

`prepare_runtime` and `start_app` are both implemented by `RuntimeController`, so a runtime declares both or neither. In `prepare_runtime` the core starts only the services that data is imported into, such as the database; in `start_app` it starts the rest. `RuntimeController` also embeds `CommandExecutor`, which database adapters use to run their tools inside a service, for example `pg_dump`. Command arguments must not contain secrets: values go in `ServiceCommand.Env`, which reaches the service through the environment.

Registration fails if an adapter declares a phase without implementing its interface, or implements an interface without declaring its phase.

## Rules

- `Discover` and `Plan` are read-only.
- Every method takes a `context.Context` and honors cancellation.
- Errors are `*domain.Error` with a stable code. Messages never contain secret values.
- Payload files go through `ArtifactWriter` and `ArtifactReader`. The core decides where they live in the archive; the adapter names files relative to its resource namespace and marks sensitive ones.
- An adapter does not encrypt or compress the archive and does not import another adapter.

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

- An adapter imports only `internal/domain`, `internal/contracts`, `internal/policy`, and `internal/platform`, and never another adapter.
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
