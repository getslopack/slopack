# Fixture: FastAPI with SQLite

A synthetic project for tests, run without Docker: a FastAPI application that returns the rows of `notes` in `data/app.db`. slopack runs it with the `python` recipe: Python and uv at the versions of `mise.toml`, the dependencies of `uv.lock`. Python has no conventional start command, so `.slopack.yaml` gives one, with the database and the checks that `verify --level application` runs.

## Start by hand

```sh
sqlite3 data/app.db < seed.sql
uv sync --frozen
uv run uvicorn main:app --port 8000
```
