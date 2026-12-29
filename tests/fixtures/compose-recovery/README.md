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

## Medium dataset

```sh
SLOPACK_DOCKER_TESTS=1 SLOPACK_RECOVERY_MEDIUM=1 go test -count=5 -v -run '^TestMigrationRecovery$' ./cmd/slopack
```

This adds 65,536 rows of 1 KiB random payloads (73.5 MiB on disk in this
run) and a 64 MiB random upload referenced by the user. The migration drops
the table and deletes the upload. The API response includes the upload's
SHA-256. The test also compares the restored row count and ordered digest
after timing the first successful API response.

Local baseline, five runs: Go 1.27.5 on macOS arm64, Docker 29.10.1
(10 CPUs, 7.65 GiB), Compose 5.8.1, PostgreSQL 17.12, Node.js 22.23.2.
Images were present locally; each fresh app container installs dependencies.
Median / worst: checkpoint 4.86 / 4.93 s, container downtime 3.89 / 3.98 s,
restore 6.12 / 6.17 s. Median archive size: 144,069,564 bytes. This is
a small local workload, not a throughput estimate for production databases.

With `pg_dump -Fc -Z1` during quiescence, five runs on the same setup
gave median / worst: checkpoint 3.08 / 3.36 s, container downtime
2.07 / 2.25 s, restore 5.94 / 6.08 s. Median archive size: 146,055,060
bytes (+1.4%). The main gain is during capture.

After batching PostgreSQL catalog queries, overlapping the libc probe,
and skipping payload writes during integrity checks and restore planning,
another five runs gave median / worst: checkpoint 2.92 / 3.14 s, container
downtime 1.99 / 2.18 s, restore 5.93 / 6.05 s. Median restore phases:
0.28 s planning, 5.49 s applying the plan including startup, 0.16 s API
check. The change in overall restore time is within run-to-run variation.

Overlapping the uploads import with PostgreSQL after its target checks
gave median / worst restore of 5.68 / 5.74 s in five runs. Median phases:
0.28 s planning, 5.23 s applying the plan including startup, 0.16 s API
check. Both imports must finish successfully before the app starts.

Reading Docker health status directly through Compose `ps` after detached
startup gave median / worst restore of 4.83 / 4.88 s in five runs. Median
phases: 0.29 s planning, 4.36 s applying the plan including startup, 0.16 s
API check. Both health checks still run at the fixture's original 1 s interval.

Set `SLOPACK_RECOVERY_MEDIUM=repeated` to exercise compressible rows
instead: each row repeats its own 32-byte hash 32 times. The upload stays
random. In a single comparison, disabling dump compression (`-Z0`) took
2.93 s to checkpoint this workload versus 2.12 s at `-Z1`. Both the
dump and its verification stream pass through Docker.
