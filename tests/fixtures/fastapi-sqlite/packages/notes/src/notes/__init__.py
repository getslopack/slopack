import sqlite3


def read(path):
    # Read-only, so that a check never changes the restored data.
    db = sqlite3.connect(f"file:{path}?mode=ro", uri=True)
    try:
        rows = db.execute("SELECT body FROM notes ORDER BY id").fetchall()
    finally:
        db.close()
    return [r[0] for r in rows]
