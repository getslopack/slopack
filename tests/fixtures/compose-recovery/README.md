# Recover a failed migration

Run from the repository root with Go 1.27+, Git and Docker Compose v2 or
newer. Docker needs access to `postgres:17-alpine`, `node:22-slim` and the
npm registry. No host ports or existing project data are needed.

```sh
SLOPACK_DOCKER_TESTS=1 go test -count=1 -v -run '^TestMigrationRecovery$' ./cmd/slopack
```

The test creates a temporary Git repository, an age key and two separate
Compose projects. It uses the real CLI entry point with JSON reports.

1. `GET /users/1` reads Ada's row from PostgreSQL and hashes the SVG named by
   that row in the uploads volume. The test computes the expected hash separately.
2. `checkpoint "before migration" --consistency quiesced` captures the running
   project, including `.env`, the Git index, unstaged edits and an untracked
   file. It checks archive integrity before publishing the checkpoint.
3. A migration changes the server, drops the avatar column, renames Ada and
   deletes the SVG. Git restores the server source. After restart `/health`
   succeeds but `/users/1` returns HTTP 503 (PostgreSQL `42703`).
4. `restore <checkpoint-id> --to <new-directory> --start` runs after a dry run and
   approval. The new API must return HTTP 200 with the original name, file
   name and hash. The broken project must still return 503, with its changed
   row and missing file. Both stacks and their volumes are removed on cleanup.

Use `-count=5` for repeated timings. Restore time includes planning, npm
installation, startup and the API request. Container downtime measures Docker
`die` to `start` when events are available, not time to the first healthy
request. This tiny fixture tests local recovery, not fixed host ports,
explicitly shared resources, offline recovery or transfer to another machine.
