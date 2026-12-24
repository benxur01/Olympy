package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

const (
	EngineSQLite   = "sqlite"
	EnginePostgres = "postgres"
)

// resolveDatabase picks the engine from OLYMPY_DB_ENGINE and DATABASE_URL.
// Contradictory settings are an error rather than a guess: falling back to SQLite
// on a host with a temporary disk looks healthy and loses all data on restart.
func resolveDatabase(engine, databaseURL string) (string, string, error) {
	engine = strings.ToLower(strings.TrimSpace(engine))
	databaseURL = strings.TrimSpace(databaseURL)

	switch engine {
	case "", EngineSQLite, EnginePostgres:
	default:
		return "", "", fmt.Errorf("OLYMPY_DB_ENGINE %q is not supported (use sqlite or postgres)", engine)
	}
	if engine == EngineSQLite && databaseURL != "" {
		return "", "", errors.New("DATABASE_URL is set but OLYMPY_DB_ENGINE=sqlite; set OLYMPY_DB_ENGINE=postgres or remove DATABASE_URL")
	}
	if engine == EnginePostgres && databaseURL == "" {
		return "", "", errors.New("OLYMPY_DB_ENGINE=postgres needs DATABASE_URL")
	}
	if databaseURL == "" {
		return EngineSQLite, "", nil
	}

	databaseURL, err := normalizePostgresURL(databaseURL)
	if err != nil {
		return "", "", err
	}
	return EnginePostgres, databaseURL, nil
}

// normalizePostgresURL checks DATABASE_URL and fills in safe connection defaults.
// Its errors never quote the URL, because even a parse error can contain the password.
func normalizePostgresURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	valid := err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") && u.Hostname() != ""
	// A password with an unescaped @, / or # can still parse, only into the wrong parts.
	if !valid || u.User == nil || strings.Count(raw, "@") != 1 || strings.Contains(raw, "#") {
		return "", errors.New("DATABASE_URL must look like postgresql://user:password@host:5432/dbname, with special characters in the password percent-encoded")
	}
	if u.Port() == "6543" && strings.HasSuffix(u.Hostname(), ".pooler.supabase.com") {
		return "", errors.New("DATABASE_URL uses Supabase's transaction pooler (port 6543), which breaks prepared statements; copy the Session pooler string (port 5432)")
	}

	query := u.Query()
	if query.Get("sslmode") == "" {
		query.Set("sslmode", "require")
	}
	if query.Get("connect_timeout") == "" {
		query.Set("connect_timeout", "10")
	}
	u.RawQuery = query.Encode()
	return u.String(), nil
}
