package bindings

import "testing"

// A database PaaSOut runs on the server speaks no TLS. Go's lib/pq defaults to sslmode=require
// and refuses such a connection (golden test: a Go app moved to Coolify answered "database
// error"), so the URL an app gets for an on-server Postgres says sslmode=disable. An sslmode the
// URL already has is kept, and other databases are untouched.
func TestLocalDBURL(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://app:pw@db:5432/app":                    "postgres://app:pw@db:5432/app?sslmode=disable",
		"postgresql://app:pw@db:5432/app":                  "postgresql://app:pw@db:5432/app?sslmode=disable",
		"postgres://app:pw@db:5432/app?connect_timeout=10": "postgres://app:pw@db:5432/app?connect_timeout=10&sslmode=disable",
		"postgres://app:pw@db:5432/app?sslmode=require":    "postgres://app:pw@db:5432/app?sslmode=require",
		"mysql://app:pw@db:3306/app":                       "mysql://app:pw@db:3306/app",
		"redis://db:6379":                                  "redis://db:6379",
		"${PAASOUT_DB_URL}":                                "${PAASOUT_DB_URL}",
		"":                                                 "",
	} {
		if got := LocalDBURL(in); got != want {
			t.Errorf("LocalDBURL(%q) = %q, want %q", in, got, want)
		}
	}
}
