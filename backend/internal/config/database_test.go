package config

import (
	"net/url"
	"strings"
	"testing"
)

func TestResolveDatabase(t *testing.T) {
	const pooler = "postgresql://postgres.ref:secret@aws-0-us-east-2.pooler.supabase.com:5432/postgres"

	cases := []struct {
		name, engine, url string
		want              string
		wantErr           string
	}{
		{name: "defaults to sqlite", want: EngineSQLite},
		{name: "explicit sqlite", engine: "sqlite", want: EngineSQLite},
		{name: "url alone selects postgres", url: pooler, want: EnginePostgres},
		{name: "explicit postgres", engine: " Postgres ", url: " " + pooler + "\n", want: EnginePostgres},
		{name: "postgres without url", engine: "postgres", wantErr: "needs DATABASE_URL"},
		{name: "leftover sqlite setting", engine: "sqlite", url: pooler, wantErr: "OLYMPY_DB_ENGINE=postgres"},
		{name: "unknown engine", engine: "mysql", wantErr: "not supported"},
		{name: "transaction pooler", url: strings.Replace(pooler, "5432", "6543", 1), wantErr: "Session pooler"},
		{name: "wrong scheme", url: "mysql://root:secret@localhost/db", wantErr: "must look like"},
		{name: "placeholder left in", url: strings.Replace(pooler, "secret", "[YOUR-PASSWORD]", 1), wantErr: "percent-encoded"},
		{name: "unescaped hash", url: strings.Replace(pooler, "secret", "sec#ret", 1), wantErr: "percent-encoded"},
		{name: "unescaped at sign", url: strings.Replace(pooler, "secret", "s@sec/ret", 1), wantErr: "percent-encoded"},
		{name: "unescaped slash", url: strings.Replace(pooler, "secret", "12/sec", 1), wantErr: "percent-encoded"},
		{name: "unescaped question mark", url: strings.Replace(pooler, "secret", "12?sec", 1), wantErr: "percent-encoded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, _, err := resolveDatabase(tc.engine, tc.url)
			if tc.wantErr == "" {
				if err != nil || engine != tc.want {
					t.Fatalf("got engine %q, error %v; want %q", engine, err, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got error %v, want one containing %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "sec") {
				t.Fatalf("error leaks the password: %v", err)
			}
		})
	}
}

func TestNormalizePostgresURL(t *testing.T) {
	got, err := normalizePostgresURL("postgresql://postgres.ref:p%40ss%2Fw%3Ard%231%3F@db.example.com:5432/postgres")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if password, _ := u.User.Password(); password != "p@ss/w:rd#1?" {
		t.Errorf("password changed to %q", password)
	}
	if u.Query().Get("sslmode") != "require" || u.Query().Get("connect_timeout") != "10" {
		t.Errorf("missing connection defaults in %q", u.RawQuery)
	}

	got, err = normalizePostgresURL("postgres://dev:dev@localhost:5432/olympy?sslmode=disable")
	if err != nil || !strings.Contains(got, "sslmode=disable") {
		t.Errorf("explicit sslmode must be kept, got %q, %v", got, err)
	}
}
