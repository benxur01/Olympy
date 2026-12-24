package database

import (
	"fmt"
	"log"
	"olympy-backend-go/internal/config"
	"olympy-backend-go/internal/models"
	"os"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var DB *gorm.DB

// schemaModels lists every model that owns a table.
var schemaModels = []interface{}{
	// Core
	&models.User{},
	&models.EducationCenter{},
	&models.CenterMembership{},
	&models.Subject{},
	&models.Olympiad{},
	&models.Question{},
	&models.TestAttempt{},
	&models.TestAnswer{},
	&models.Notification{},
	// Gamification
	&models.RewardProduct{},
	&models.RewardRedemption{},
	&models.CoinTransaction{},
	&models.DailyGoal{},
	&models.DailyQuestion{},
	&models.DailyQuestionAnswer{},
	&models.WeeklyContest{},
	&models.WeeklyContestResult{},
	// Billing
	&models.SubscriptionPlan{},
	&models.UserSubscription{},
	&models.PaymentTransaction{},
	&models.PromoCode{},
	// Moderation & Audit
	&models.ModerationFlag{},
	&models.BlockedIP{},
	&models.AuditLog{},
	&models.SupportMessage{},
	// Anti-cheat & Multimodal testing
	&models.TestSession{},
	&models.EvidenceSnapshot{},
	&models.CodeSubmission{},
	&models.EssayGrade{},
	&models.SpeakingAnswer{},
	&models.OTPVerification{},
}

// MigrateSchema runs GORM auto-migrations for all platform models.
func MigrateSchema(db *gorm.DB) error {
	return db.AutoMigrate(schemaModels...)
}

// InitTestDB initializes an isolated SQLite database for automated tests.
func InitTestDB(dsn string) (*gorm.DB, error) {
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, err
	}
	if err := MigrateSchema(db); err != nil {
		return nil, err
	}
	DB = db
	return db, nil
}

// InitDB connects to the configured database, migrates it and fills in the starting data.
func InitDB(cfg *config.Config) *gorm.DB {
	db, err := open(cfg)
	if err != nil {
		log.Fatalf("Database startup failed: %v", err)
	}
	DB = db
	return DB
}

func open(cfg *config.Config) (*gorm.DB, error) {
	onPostgres := cfg.DBEngine == config.EnginePostgres
	production := onPostgres || os.Getenv("GIN_MODE") == "release"

	logLevel := logger.Info
	if production {
		logLevel = logger.Warn
	}
	gormConfig := &gorm.Config{Logger: logger.Default.LogMode(logLevel)}

	var db *gorm.DB
	var err error
	if onPostgres {
		db, err = openPostgres(cfg.DatabaseURL, gormConfig)
	} else {
		dbPath := cfg.DBName
		if dbPath == "" {
			dbPath = "olympy.db"
		}
		db, err = gorm.Open(sqlite.Open(dbPath), gormConfig)
	}
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}

	log.Printf("Migrating database models (%s)...", cfg.DBEngine)
	if err := MigrateSchema(db); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if onPostgres {
		if err := enableRowLevelSecurity(db); err != nil {
			return nil, fmt.Errorf("enable row level security: %w", err)
		}
	}
	log.Println("Database models migrated successfully!")

	// The demo accounts have public passwords, so they exist only in local development.
	if production {
		if err := SeedCatalog(db); err != nil {
			return nil, fmt.Errorf("seed: %w", err)
		}
	} else {
		SeedDatabase(db)
	}
	if err := BootstrapAdmin(db, cfg.AdminPhone, cfg.AdminPassword); err != nil {
		return nil, err
	}
	return db, nil
}
