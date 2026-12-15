const express = require("express");
const { DatabaseSync } = require("node:sqlite");

const app = express();

app.get("/", (req, res) => {
  // Read-only, so that a check never changes the restored data.
  const db = new DatabaseSync("data/app.db", { readOnly: true });
  const notes = db.prepare("SELECT body FROM notes ORDER BY id").all();
  db.close();
  res.json({ notes: notes.map((n) => n.body) });
});

app.listen(Number(process.env.PORT || 3000), "127.0.0.1");
