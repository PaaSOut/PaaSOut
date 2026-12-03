"""A tiny App Platform-style Python app: counts visits in Postgres."""
import os
from http.server import BaseHTTPRequestHandler, HTTPServer

import psycopg


def visits() -> int:
    with psycopg.connect(os.environ["DATABASE_URL"]) as conn:
        conn.execute("CREATE TABLE IF NOT EXISTS visits (id serial PRIMARY KEY, at timestamptz DEFAULT now())")
        conn.execute("INSERT INTO visits DEFAULT VALUES")
        return conn.execute("SELECT count(*) FROM visits").fetchone()[0]


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/healthz":
            body, code = b"ok", 200
        else:
            try:
                body, code = f"hello from python on {os.environ.get('APP_NAME', 'paasout')}: {visits()} visits\n".encode(), 200
            except Exception:
                body, code = b"database error\n", 500
        self.send_response(code)
        self.end_headers()
        self.wfile.write(body)


HTTPServer(("", int(os.environ.get("PORT", "8080"))), Handler).serve_forever()
