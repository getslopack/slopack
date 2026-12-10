# Project Time Machine (`ptm`)

Git saves your code. PTM saves your entire project.

PTM is a local-first CLI for portable, encrypted, verifiable snapshots of a software project: source, data, configuration, secrets, and the execution environment, with an explicit report of what can and cannot be restored.

**Status:** bootstrap. The `ptm` command is a stub. `inspect`, `snapshot`, `verify`, and `restore` are not implemented. The intended first release is specified in [docs/ptm_mvp_final.md](docs/ptm_mvp_final.md). That document is the product specification, not a description of the current binary.

## Module

`github.com/getslopack/slopack`

Releases are not published yet. Build from a checkout.

## Requirements

Go 1.27 or newer. Docker is not required to build or test this stub.

## Build

```bash
go build -o ptm ./cmd/ptm
./ptm
```

## Test

```bash
go test -race ./...
```

## License

[MIT License](LICENSE). Copyright 2026 Simon Hudishkin.

## Security

PTM is designed to handle secrets and access to a local Docker daemon. Report vulnerabilities privately. See [SECURITY.md](SECURITY.md).

Do not commit age identities, `.env` files, database dumps, `.ptm` archives, or registry credentials.
