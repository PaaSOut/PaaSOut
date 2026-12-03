// A tiny App Platform-style Node app: counts visits in Postgres.
const http = require("http");
const { Pool } = require("pg");

const pool = new Pool({ connectionString: process.env.DATABASE_URL, ssl: process.env.DATABASE_SSL === "true" ? { rejectUnauthorized: false } : undefined });

async function visits() {
  await pool.query("CREATE TABLE IF NOT EXISTS visits (id serial PRIMARY KEY, at timestamptz DEFAULT now())");
  await pool.query("INSERT INTO visits DEFAULT VALUES");
  const { rows } = await pool.query("SELECT count(*)::int AS n FROM visits");
  return rows[0].n;
}

http.createServer(async (req, res) => {
  if (req.url === "/healthz") return res.end("ok");
  try {
    res.end(`hello from node on ${process.env.APP_NAME || "paasout"}: ${await visits()} visits\n`);
  } catch (e) {
    res.statusCode = 500;
    res.end("database error\n");
  }
}).listen(process.env.PORT || 8080);
