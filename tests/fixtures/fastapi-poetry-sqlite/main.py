import sqlite3

from fastapi import FastAPI

app = FastAPI()


@app.get("/")
def notes():
    # Read-only, so that a check never changes the restored data.
    db = sqlite3.connect("file:data/app.db?mode=ro", uri=True)
    try:
        rows = db.execute("SELECT body FROM notes ORDER BY id").fetchall()
    finally:
        db.close()
    return {"notes": [r[0] for r in rows]}
