// A tiny App Platform-style Go app: counts visits in Postgres.
package main

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"

	_ "github.com/lib/pq"
)

func main() {
	db, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	http.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	http.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		var n int
		_, err := db.Exec("CREATE TABLE IF NOT EXISTS visits (id serial PRIMARY KEY, at timestamptz DEFAULT now())")
		if err == nil {
			_, err = db.Exec("INSERT INTO visits DEFAULT VALUES")
		}
		if err == nil {
			err = db.QueryRow("SELECT count(*) FROM visits").Scan(&n)
		}
		if err != nil {
			http.Error(w, "database error", 500)
			return
		}
		fmt.Fprintf(w, "hello from go on %s: %d visits\n", os.Getenv("APP_NAME"), n)
	})
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Fatal(http.ListenAndServe(":"+port, nil))
}
