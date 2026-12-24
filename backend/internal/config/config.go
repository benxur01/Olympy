package config

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"

	"github.com/joho/godotenv"
)

type Config struct {
	Port           string
	DBEngine       string // EngineSQLite or EnginePostgres
	DBName         string // SQLite file
	DatabaseURL    string // Postgres connection URL
	JWTSecret      string
	AllowedOrigins string
	AdminPhone     string
	AdminPassword  string
}

func generateEphemeralSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		log.Fatalf("Failed to generate fallback JWT secret: %v", err)
	}
	return hex.EncodeToString(b)
}

func LoadConfig() *Config {
	_ = godotenv.Load()

	port := os.Getenv("PORT")
	if port == "" {
		port = "8000"
	}

	dbEngine, databaseURL, err := resolveDatabase(os.Getenv("OLYMPY_DB_ENGINE"), os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatalf("Invalid database settings: %v", err)
	}

	dbName := os.Getenv("OLYMPY_DB_NAME")
	if dbName == "" {
		dbName = "olympy.db"
	}

	jwtSecret := os.Getenv("JWT_SECRET")
	if jwtSecret == "" {
		if os.Getenv("GIN_MODE") == "release" {
			log.Fatal("JWT_SECRET environment variable must be set in release mode")
		}
		log.Println("[WARN] JWT_SECRET not set; generating ephemeral development secret")
		jwtSecret = generateEphemeralSecret()
	}

	allowedOrigins := os.Getenv("ALLOWED_ORIGINS")
	if allowedOrigins == "" {
		allowedOrigins = "http://localhost:5173,http://127.0.0.1:5173"
	}

	return &Config{
		Port:           port,
		DBEngine:       dbEngine,
		DBName:         dbName,
		DatabaseURL:    databaseURL,
		JWTSecret:      jwtSecret,
		AllowedOrigins: allowedOrigins,
		AdminPhone:     os.Getenv("OLYMPY_ADMIN_PHONE"),
		AdminPassword:  os.Getenv("OLYMPY_ADMIN_PASSWORD"),
	}
}
