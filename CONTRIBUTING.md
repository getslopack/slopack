# Contributing

## Build and test

Go 1.27 or newer is required.

```bash
go build -o slopack ./cmd/slopack
go test -race ./...
go install golang.org/x/vuln/cmd/govulncheck@v1.10.0
govulncheck ./...
golangci-lint run
```

`golangci-lint` v2.16.0 matches CI. Configuration is `.golangci.yml`.

## Pull requests

- Keep a change focused on one thing.
- Run `go test -race ./...` before opening the pull request.
- Do not commit age identities, `.env` files, database dumps, `.slopack` archives, registry credentials, or data from a real project.
- Fixtures under `tests/fixtures` are synthetic public data only.
- Update the documentation in the same pull request when you change a public contract.

## CI on fork pull requests

The CI workflow runs on `pull_request`, not `pull_request_target`. A pull request from a fork gets a read-only token and no repository secrets. The current checks do not need secrets.

Signing, notarization, and pushes to the container registry run only in the main repository: releases on tag pushes, the helper image on pushes to `main` or when started by hand. They never run on fork pull requests.

## Security

Report vulnerabilities privately. See [SECURITY.md](SECURITY.md).
