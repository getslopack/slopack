# Fixture: Compose without a database

A synthetic project for tests: one service `web` that serves `site/` over HTTP from a relative bind mount, and keeps uploads in the named volume `uploads`. It has no database, no secrets, and no `.slopack.yaml`, so slopack packs it with defaults. Nothing is built; `web` uses `busybox:1.37`.

## Start by hand

```sh
docker compose up --detach --wait
docker compose down
```
