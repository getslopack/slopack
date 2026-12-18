const { createServer } = require("node:http");
const { readFile } = require("node:fs/promises");
const { createHash } = require("node:crypto");
const { Pool } = require("pg");

const db = new Pool({
  host: "db", user: "app", database: "app", password: process.env.POSTGRES_PASSWORD,
});

const server = createServer(async (req, res) => {
  if (req.url === "/health") return res.end("ready");
  if (req.url !== "/users/1") return res.writeHead(404).end();
  try {
    const { rows: [user] } = await db.query("select name, avatar from users where id = 1");
    const file = await readFile(`/uploads/${user.avatar}`);
    res.end(`${user.name}:${user.avatar}:${createHash("sha256").update(file).digest("hex")}`);
  } catch (err) {
    res.writeHead(503).end(err.code);
  }
}).listen(8080);

process.on("SIGTERM", () => server.close(() => db.end()));
