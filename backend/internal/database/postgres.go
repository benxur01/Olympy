package database

import (
	"fmt"
	"strings"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func openPostgres(databaseURL string, gormConfig *gorm.Config) (*gorm.DB, error) {
	// SQLite never enforced foreign keys here, and the API relies on that: deleting
	// an olympiad or a question leaves the students' attempts and answers in place.
	gormConfig.DisableForeignKeyConstraintWhenMigrating = true

	db, err := gorm.Open(postgres.Open(databaseURL), gormConfig)
	if err != nil {
		if strings.Contains(databaseURL, ".supabase.co:") {
			err = fmt.Errorf("%w (Supabase's direct host needs IPv6; on Render use the Session pooler string)", err)
		}
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	// Supabase's session pooler gives a free project 15 connections, and during a
	// deploy the old and the new server hold theirs at the same time.
	sqlDB.SetMaxOpenConns(5)
	sqlDB.SetMaxIdleConns(5)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)
	return db, nil
}

// enableRowLevelSecurity keeps Supabase's public Data API away from our tables. That
// API can expose the whole schema, password hashes included, to anyone holding the
// project's public key. With row level security on and no policies it returns nothing,
// while this server connects as the tables' owner and is not restricted.
func enableRowLevelSecurity(db *gorm.DB) error {
	tables := make([]string, 0, len(schemaModels))
	for _, model := range schemaModels {
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(model); err != nil {
			return err
		}
		tables = append(tables, stmt.Schema.Table)
	}

	var unprotected []string
	err := db.Raw(`SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND NOT c.relrowsecurity AND c.relname IN ?`, tables).
		Scan(&unprotected).Error
	if err != nil {
		return err
	}
	for _, table := range unprotected {
		if err := db.Exec("ALTER TABLE ? ENABLE ROW LEVEL SECURITY", clause.Table{Name: table}).Error; err != nil {
			return err
		}
	}
	return nil
}
