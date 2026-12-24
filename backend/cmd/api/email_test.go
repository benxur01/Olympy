package main

import (
	"fmt"
	"net/http"
	"olympy-backend-go/internal/database"
	"olympy-backend-go/internal/models"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// requestEmailCode asks for a code for an address and reads it from the database, because
// codes are not sent anywhere yet.
func requestEmailCode(t *testing.T, router *gin.Engine, email, token string) string {
	t.Helper()
	resp := performJSON(router, http.MethodPost, "/api/auth/email/link/start/", map[string]string{"email": email}, token)
	if resp.Code != http.StatusOK {
		t.Fatalf("start: got %d: %s", resp.Code, resp.Body.String())
	}
	var otp models.OTPVerification
	if err := database.DB.Where("purpose = ? AND is_used = ?", "email_link", false).Last(&otp).Error; err != nil {
		t.Fatal(err)
	}
	return otp.Code
}

func checkEmail(t *testing.T, router *gin.Engine, token, when, want string) {
	t.Helper()
	resp := performJSON(router, http.MethodGet, "/api/me/", nil, token)
	me := decode[struct {
		Email         *string
		EmailVerified bool `json:"email_verified"`
	}](t, resp.Body.Bytes())
	email := "none"
	if me.Email != nil {
		email = *me.Email
	}
	if got := fmt.Sprintf("%s verified=%v", email, me.EmailVerified); got != want {
		t.Errorf("%s: got %s, want %s", when, got, want)
	}
}

func TestOnlyTheEmailThatGotTheCodeIsVerified(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	confirm := func(body map[string]string) int {
		return performJSON(router, http.MethodPost, "/api/auth/email/link/confirm/", body, student).Code
	}

	code := requestEmailCode(t, router, "ali@example.com", student)
	if got := confirm(map[string]string{"code": "000000"}); got != http.StatusBadRequest {
		t.Errorf("wrong code: got %d, want 400", got)
	}
	checkEmail(t, router, student, "after a wrong code", "none verified=false")

	// The code went to ali@example.com, whatever address the request names.
	if got := confirm(map[string]string{"code": code, "email": "birov@example.com"}); got != http.StatusOK {
		t.Errorf("right code: got %d, want 200", got)
	}
	checkEmail(t, router, student, "after the right code", "ali@example.com verified=true")

	// The page sends only the code.
	code = requestEmailCode(t, router, "ali.yangi@example.com", student)
	if got := confirm(map[string]string{"code": code}); got != http.StatusOK {
		t.Errorf("code without an address: got %d, want 200", got)
	}
	checkEmail(t, router, student, "after a second address", "ali.yangi@example.com verified=true")

	// Editing the profile must not carry the mark over to an address without a code.
	edit := func(email string) {
		t.Helper()
		if resp := performJSON(router, http.MethodPatch, "/api/me/", map[string]string{"full_name": "Ali", "email": email}, student); resp.Code != http.StatusOK {
			t.Errorf("edit the profile: got %d: %s", resp.Code, resp.Body.String())
		}
	}
	edit("ali.yangi@example.com")
	checkEmail(t, router, student, "profile saved with the same address", "ali.yangi@example.com verified=true")
	edit("birov@example.com")
	checkEmail(t, router, student, "profile saved with another address", "birov@example.com verified=false")
}

func TestAnEmailOfAnotherAccountIsNotLinked(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	if err := database.DB.Model(&models.User{}).Where("id = ?", 3).Update("email", "band@example.com").Error; err != nil {
		t.Fatal(err)
	}

	code := requestEmailCode(t, router, "band@example.com", student)
	resp := performJSON(router, http.MethodPost, "/api/auth/email/link/confirm/", map[string]string{"code": code, "email": "band@example.com"}, student)
	if resp.Code != http.StatusConflict {
		t.Errorf("got %d, want 409: %s", resp.Code, resp.Body.String())
	}
	checkEmail(t, router, student, "after the refusal", "none verified=false")
}

func TestSavingTheProfileWhileLinkingKeepsTheRightEmailVerified(t *testing.T) {
	router, _ := setupTestApp(t)
	requirePostgres(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	saveProfile := func(int) {
		performJSON(router, http.MethodPatch, "/api/me/", map[string]string{"email": "birov@example.com"}, student)
	}
	saveProfile(0)

	whileLocked(t, 1, func(tx *gorm.DB) error {
		return tx.Model(&models.User{}).Where("id = ?", 4).Updates(map[string]interface{}{"email": "ali@example.com", "email_verified": true}).Error
	}, saveProfile)
	checkEmail(t, router, student, "after both requests", "birov@example.com verified=false")
}
