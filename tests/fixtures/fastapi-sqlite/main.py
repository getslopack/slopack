from fastapi import FastAPI

import notes

app = FastAPI()


@app.get("/")
def index():
    return {"notes": notes.read("data/app.db")}
