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
| `import_data` | `Restorer` |
| `check` | `Verifier` |
| `cleanup` | `Cleaner` |

`preflight`, `pack`, and `extract` are run by the core, and an adapter cannot declare them. `prepare_runtime` and `start_app` belong to a runtime contract that does not exist yet; until it does, declaring them is rejected.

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

| Code | Meaning |
|---|---|
| `registry.invalid_adapter` | Descriptor is incomplete, or declared phases do not match implemented interfaces. |
| `registry.duplicate_adapter` | Two adapters share an ID. |
| `registry.adapter_not_found` | No adapter with the requested ID, or none matching the kind and features. |
| `registry.adapter_kind_mismatch` | The resource names an adapter that handles another kind. |
| `registry.ambiguous_adapter` | Several adapters match; the resource must name one. |

Codes are provisional until `docs/error-codes.md` is written.
