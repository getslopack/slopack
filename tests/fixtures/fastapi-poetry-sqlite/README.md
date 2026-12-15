# Fixture: FastAPI with SQLite, through Poetry

The application of [fastapi-sqlite](../fastapi-sqlite), with its dependencies in `poetry.lock` instead of `uv.lock`. slopack runs it with the `python` recipe and Poetry, at the versions of `mise.toml`. `.slopack.yaml` gives the start command, the database, and the checks that `verify --level application` runs.

## Start by hand

```sh
sqlite3 data/app.db < seed.sql
poetry install --no-root
poetry run uvicorn main:app --port 8000
```
