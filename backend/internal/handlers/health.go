package handlers

import (
	"context"
	"net/http"
	"olympy-backend-go/internal/database"
	"time"

	"github.com/gin-gonic/gin"
)

func HealthCheck(c *gin.Context) {
	// Render fails a health check that takes longer than five seconds, so a database
	// that hangs must not hold up the answer.
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()

	dbStatus := "ok"
	sqlDB, err := database.DB.DB()
	if err != nil || sqlDB.PingContext(ctx) != nil {
		dbStatus = "unreachable"
	}

	c.JSON(http.StatusOK, gin.H{
		"status":      "ok",
		"service":     "olympy-api-go",
		"version":     "2.0.0-golang",
		"database":    dbStatus,
		"timestamp":   time.Now().UTC().Format(time.RFC3339),
		"environment": "production",
	})
}
