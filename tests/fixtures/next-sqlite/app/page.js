import { DatabaseSync } from "node:sqlite";

// Read the database on every request, not once at build time.
export const dynamic = "force-dynamic";

export default function Page() {
  const db = new DatabaseSync("data/app.db", { readOnly: true });
  const notes = db.prepare("SELECT body FROM notes ORDER BY id").all();
  db.close();
  return (
    <main>
      <h1>{notes.length} notes</h1>
      <ul>
        {notes.map((n) => (
          <li key={n.body}>{n.body}</li>
        ))}
      </ul>
    </main>
  );
}
