package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"olympy-backend-go/internal/config"
	"olympy-backend-go/internal/database"
	"olympy-backend-go/internal/models"
	"olympy-backend-go/internal/services"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// newTestConfig points at a new SQLite file or, when OLYMPY_TEST_DATABASE_URL is set, at a
// new schema on that Postgres server. The schema is dropped after the test and nothing
// outside it is touched.
func newTestConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := &config.Config{
		Port:           "8000",
		DBEngine:       config.EngineSQLite,
		DBName:         filepath.Join(t.TempDir(), "test.db"),
		JWTSecret:      "unit-test-jwt-secret-key",
		AllowedOrigins: "http://localhost:5173",
	}
	serverURL := os.Getenv("OLYMPY_TEST_DATABASE_URL")
	if serverURL == "" {
		return cfg
	}

	server, err := sql.Open("pgx", serverURL)
	if err != nil {
		t.Fatalf("OLYMPY_TEST_DATABASE_URL: %v", err)
	}
	schema := "olympy_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := server.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatalf("create test schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := server.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
		server.Close()
	})

	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	cfg.DBEngine = config.EnginePostgres
	cfg.DatabaseURL = u.String()
	return cfg
}

// initDB starts the database the way the server does.
func initDB(t *testing.T, cfg *config.Config) {
	t.Helper()
	sqlDB, err := database.InitDB(cfg).DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
}

func requirePostgres(t *testing.T) {
	t.Helper()
	if database.DB.Dialector.Name() != "postgres" {
		t.Skip("needs OLYMPY_TEST_DATABASE_URL: SQLite allows only one writer at a time")
	}
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

func countRows(t *testing.T, model interface{}) int64 {
	t.Helper()
	var n int64
	if err := database.DB.Model(model).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func TestQuestionsComeBackInOrder(t *testing.T) {
	router, _ := setupTestApp(t)
	teacher, _, _ := loginTestUser(t, router, "+998901112233", "teacher123")

	// Move the first question to the end.
	if err := database.DB.Model(&models.Question{}).Where("id = ?", 1).Update("order", 9).Error; err != nil {
		t.Fatal(err)
	}

	bank := performJSON(router, http.MethodGet, "/api/questions/?olympiad=1", nil, teacher)
	exam := performJSON(router, http.MethodGet, "/api/olympiads/1/questions/", nil, teacher)
	if bank.Code != http.StatusOK || exam.Code != http.StatusOK {
		t.Fatalf("expected 200 and 200, got %d and %d", bank.Code, exam.Code)
	}
	type question struct{ ID int }
	examList := decode[struct{ Questions []question }](t, exam.Body.Bytes()).Questions
	want := "[{2} {3} {4} {5} {1}]"
	if got := fmt.Sprint(decode[[]question](t, bank.Body.Bytes())); got != want {
		t.Errorf("question bank order %s, want %s", got, want)
	}
	if got := fmt.Sprint(examList); got != want {
		t.Errorf("exam order %s, want %s", got, want)
	}
}

func TestListsKeepTheirOrderAfterAnUpdate(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")

	database.DB.Model(&models.RewardProduct{}).Where("id = ?", 1).Update("stock", 5)
	database.DB.Model(&models.SubscriptionPlan{}).Where("id = ?", 1).Update("price", 1)
	database.DB.Model(&models.Subject{}).Where("id = ?", 1).Update("icon", "sigma")

	for _, path := range []string{"/api/shop/products/", "/api/billing/plans/", "/api/subjects/"} {
		resp := performJSON(router, http.MethodGet, path, nil, student)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s: got %d", path, resp.Code)
		}
		if list := decode[[]struct{ ID int }](t, resp.Body.Bytes()); len(list) < 2 || list[0].ID != 1 {
			t.Errorf("%s: want id 1 first, got %v", path, list)
		}
	}
}

func TestLongAnswersAreSaved(t *testing.T) {
	router, _ := setupTestApp(t)
	teacher, _, _ := loginTestUser(t, router, "+998901112233", "teacher123")
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")

	correct := strings.Repeat("to'g'ri javob ", 40)
	resp := performJSON(router, http.MethodPost, "/api/questions/", map[string]interface{}{
		"olympiad": 1, "text": "Insho yozing", "question_type": "essay", "correct_text": correct, "score": 10,
	}, teacher)
	if resp.Code != http.StatusCreated {
		t.Fatalf("create question: got %d: %s", resp.Code, resp.Body.String())
	}
	id := decode[struct{ ID uint }](t, resp.Body.Bytes()).ID

	essay := strings.Repeat("Bu mening inshom. ", 100)
	resp = performJSON(router, http.MethodPost, "/api/attempts/", map[string]interface{}{
		"olympiad": 1, "answers": map[string]interface{}{fmt.Sprint(id): map[string]string{"text": essay}},
	}, student)
	if resp.Code != http.StatusCreated {
		t.Fatalf("submit essay: got %d: %s", resp.Code, resp.Body.String())
	}

	var question models.Question
	var answer models.TestAnswer
	database.DB.First(&question, id)
	database.DB.Where("question_id = ?", id).First(&answer)
	if question.CorrectAnswer != correct {
		t.Errorf("correct answer has %d characters, want %d", len(question.CorrectAnswer), len(correct))
	}
	if strings.TrimSpace(answer.SelectedAnswer) != strings.TrimSpace(essay) {
		t.Errorf("essay has %d characters, want %d", len(answer.SelectedAnswer), len(essay))
	}
}

func TestRestartKeepsTheData(t *testing.T) {
	setupTestApp(t)
	schema := func() (out []string) {
		query := "SELECT sql FROM sqlite_master ORDER BY name"
		if database.DB.Dialector.Name() == "postgres" {
			query = "SELECT concat_ws(' ', table_name, column_name, data_type, character_maximum_length, column_default) FROM information_schema.columns WHERE table_schema = current_schema() ORDER BY 1"
		}
		database.DB.Raw(query).Scan(&out)
		return out
	}
	var before, after models.EducationCenter
	database.DB.First(&before)
	schemaBefore := schema()

	if err := database.MigrateSchema(database.DB); err != nil {
		t.Fatalf("second start: %v", err)
	}

	database.DB.First(&after)
	if after.ID == 0 || fmt.Sprintf("%+v", after) != fmt.Sprintf("%+v", before) {
		t.Errorf("center changed from %+v to %+v", before, after)
	}
	if got := schema(); strings.Join(got, "\n") != strings.Join(schemaBefore, "\n") {
		t.Errorf("the second start changed the schema")
	}
}

func TestOrganizationRegistrationUsesDefaults(t *testing.T) {
	router, _ := setupTestApp(t)
	name := strings.Repeat("Abdurahmon ", 9) + "Karimov" // longer than 60 characters

	resp := performJSON(router, http.MethodPost, "/api/auth/register-organization/", map[string]interface{}{
		"full_name": name, "phone": "+998935554433", "password": "parol-12345",
		"center": map[string]interface{}{"name": "Yangi markaz"},
	}, "")
	if resp.Code != http.StatusCreated {
		t.Fatalf("got %d: %s", resp.Code, resp.Body.String())
	}
	var center models.EducationCenter
	if err := database.DB.Preload("Owner").Where("name = ?", "Yangi markaz").First(&center).Error; err != nil {
		t.Fatal(err)
	}
	if center.OrganizationType != "O'quv markaz" || center.Country != "O'zbekiston" {
		t.Errorf("defaults are %q and %q", center.OrganizationType, center.Country)
	}
	if center.Owner.FullName != name {
		t.Errorf("owner name is %q", center.Owner.FullName)
	}
}

func TestAnsweredQuestionAndOlympiadCanBeDeleted(t *testing.T) {
	router, _ := setupTestApp(t)
	teacher, _, _ := loginTestUser(t, router, "+998901112233", "teacher123")
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")

	submit := performJSON(router, http.MethodPost, "/api/attempts/", map[string]interface{}{
		"olympiad": 1, "answers": map[string]interface{}{"1": 1, "2": 2},
	}, student)
	if submit.Code != http.StatusCreated {
		t.Fatalf("submit: got %d", submit.Code)
	}
	for _, path := range []string{"/api/questions/1/", "/api/olympiads/1/"} {
		if resp := performJSON(router, http.MethodDelete, path, nil, teacher); resp.Code != http.StatusNoContent {
			t.Errorf("DELETE %s: got %d: %s", path, resp.Code, resp.Body.String())
		}
	}
	if n := countRows(t, &models.TestAnswer{}); n != 2 {
		t.Errorf("%d answers left, want 2", n)
	}
}

// GORM runs a condition that is a non-numeric string as SQL, so an id from the URL must
// always be a bound value. The "id" below is a condition that is true for every row.
func TestIDsFromTheURLAreNotRunAsSQL(t *testing.T) {
	router, _ := setupTestApp(t)
	admin, _, _ := loginTestUser(t, router, "+998901234567", "admin123")
	for _, row := range []interface{}{
		&models.TestAttempt{UserID: 4, OlympiadID: 1, Status: "submitted"},
		&models.ModerationFlag{FlagType: "question", Reason: "test"},
	} {
		if err := database.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	injected := url.PathEscape("(select count(*) from users)>0")
	for _, tc := range []struct{ method, path, token string }{
		{http.MethodGet, "/api/olympiads/%s/", ""},
		{http.MethodGet, "/api/centers/%s/", ""},
		{http.MethodGet, "/api/certificates/%s/download/", ""},
		{http.MethodGet, "/api/olympiads/%s/questions/", admin},
		{http.MethodGet, "/api/attempts/%s/", admin},
		{http.MethodPost, "/api/centers/%s/join/", admin},
		{http.MethodPost, "/api/admin/centers/%s/approve/", admin},
		{http.MethodPost, "/api/admin/moderation/%s/resolve/", admin},
		{http.MethodPost, "/api/admin/moderation/%s/dismiss/", admin},
		{http.MethodPatch, "/api/questions/%s/", admin},
		{http.MethodPatch, "/api/olympiads/%s/", admin},
		{http.MethodPost, "/api/olympiads/%s/publish/", admin},
		{http.MethodDelete, "/api/questions/%s/", admin},
		{http.MethodDelete, "/api/olympiads/%s/", admin},
	} {
		body := map[string]string{}
		if resp := performJSON(router, tc.method, fmt.Sprintf(tc.path, injected), body, tc.token); resp.Code != http.StatusNotFound {
			t.Errorf("%s %s with SQL as the id: got %d, want 404", tc.method, tc.path, resp.Code)
		}
		if resp := performJSON(router, tc.method, fmt.Sprintf(tc.path, "1"), body, tc.token); resp.Code/100 != 2 {
			t.Errorf("%s %s with id 1: got %d, want success: %s", tc.method, tc.path, resp.Code, resp.Body.String())
		}
	}
}

// whileLocked runs work in the background while another transaction holds rows that work
// needs, so every request reaches its first lock before any of them can finish.
func whileLocked(t *testing.T, workers int, lock func(tx *gorm.DB) error, work func(i int)) {
	t.Helper()
	tx := database.DB.Begin()
	if err := lock(tx); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); work(i) }(i)
	}
	time.Sleep(500 * time.Millisecond)
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
}

func TestParallelSubmissionsAreCountedOnce(t *testing.T) {
	router, _ := setupTestApp(t)
	requirePostgres(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	body := map[string]interface{}{"olympiad": 1, "answers": map[string]interface{}{"1": 1, "2": 2, "3": 1, "4": 2, "5": 2}}

	codes := make([]int, 4)
	whileLocked(t, len(codes), func(tx *gorm.DB) error {
		return tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("phone = ?", "+998909998877").First(&models.User{}).Error
	}, func(i int) {
		codes[i] = performJSON(router, http.MethodPost, "/api/attempts/", body, student).Code
	})

	created := 0
	for _, code := range codes {
		if code == http.StatusCreated {
			created++
		} else if code != http.StatusConflict {
			t.Errorf("unexpected status %d", code)
		}
	}
	var user models.User
	database.DB.Where("phone = ?", "+998909998877").First(&user)
	if attempts := countRows(t, &models.TestAttempt{}); created != 1 || attempts != 1 || user.Coins != 120 {
		t.Errorf("got %d accepted, %d stored, %d coins; want 1, 1 and 120", created, attempts, user.Coins)
	}
}

func TestParallelCodeGuessesRespectTheLimit(t *testing.T) {
	setupTestApp(t)
	requirePostgres(t)
	const phone = "+998909998877"
	if _, err := services.GenerateAndSaveOTP(phone, "password_reset", ""); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	checked := 0
	whileLocked(t, 12, func(tx *gorm.DB) error {
		return tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&models.OTPVerification{}).Error
	}, func(int) {
		_, err := services.VerifyOTP(phone, "password_reset", "000000")
		if err != nil && err.Error() == "noto'g'ri kod kiritildi" {
			mu.Lock()
			checked++
			mu.Unlock()
		}
	})
	if checked != services.MaxOTPAttempts {
		t.Errorf("%d guesses were checked, want %d", checked, services.MaxOTPAttempts)
	}
}

func TestApprovingAMemberKeepsNewCoins(t *testing.T) {
	router, _ := setupTestApp(t)
	requirePostgres(t)
	owner, _, _ := loginTestUser(t, router, "+998902223344", "owner123")

	var code int
	whileLocked(t, 1, func(tx *gorm.DB) error {
		return tx.Model(&models.User{}).Where("id = ?", 4).Update("coins", gorm.Expr("coins + 20")).Error
	}, func(int) {
		database.DB.Model(&models.CenterMembership{}).Where("user_id = ?", 4).Update("role", "teacher")
		code = performJSON(router, http.MethodPost, "/api/centers/1/approve-teacher/", map[string]interface{}{"user_id": 4}, owner).Code
	})

	var user models.User
	database.DB.First(&user, 4)
	if code != http.StatusOK || user.Coins != 120 || len(user.Roles) != 2 {
		t.Errorf("got status %d, %d coins, roles %v; want 200, 120 and two roles", code, user.Coins, user.Roles)
	}
}

func TestProductionStartHasNoDemoAccounts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("GIN_MODE", "release")
	cfg := newTestConfig(t)
	cfg.AdminPhone, cfg.AdminPassword = "+998 90 765 43 21", "a-long-admin-password"

	initDB(t, cfg)
	router := SetupRouter(cfg)
	login := func(phone, password string) int {
		return performJSON(router, http.MethodPost, "/api/auth/login/", map[string]string{"phone": phone, "password": password}, "").Code
	}
	if code := login("+998901234567", "admin123"); code != http.StatusUnauthorized {
		t.Errorf("demo admin login: got %d, want 401", code)
	}
	token, _, _ := loginTestUser(t, router, "+998907654321", "a-long-admin-password")
	if resp := performJSON(router, http.MethodGet, "/api/admin/users/", nil, token); resp.Code != http.StatusOK {
		t.Errorf("admin API: got %d, want 200", resp.Code)
	}

	// A restart adds nothing and does not reset a password that is already in use.
	cfg.AdminPassword = "another-long-password"
	initDB(t, cfg)
	if code := login("+998907654321", "a-long-admin-password"); code != http.StatusOK {
		t.Errorf("admin login after a restart: got %d, want 200", code)
	}
	for _, check := range []struct {
		model interface{}
		want  int64
	}{
		{&models.User{}, 1}, {&models.EducationCenter{}, 0}, {&models.Olympiad{}, 0}, {&models.Subject{}, 4},
		{&models.SubscriptionPlan{}, 3}, {&models.RewardProduct{}, 2}, {&models.DailyQuestion{}, 1},
	} {
		if n := countRows(t, check.model); n != check.want {
			t.Errorf("%T: %d rows, want %d", check.model, n, check.want)
		}
	}
}

func TestBootstrapAdminRejectsUnsafeSettings(t *testing.T) {
	setupTestApp(t)
	const password = "a-long-admin-password"
	for _, tc := range []struct{ name, phone, password string }{
		{"no password", "+998907654321", ""},
		{"no phone", "", password},
		{"short password", "+998907654321", "admin123"},
		{"not a phone number", "admin", password},
		{"phone of a regular account", "+998909998877", password},
	} {
		if err := database.BootstrapAdmin(database.DB, tc.phone, tc.password); err == nil {
			t.Errorf("%s: expected an error", tc.name)
		} else if strings.Contains(err.Error(), password) {
			t.Errorf("%s: the error leaks the password", tc.name)
		}
	}
	if n := countRows(t, &models.User{}); n != 4 {
		t.Errorf("%d users, want the 4 demo users", n)
	}
	var student models.User
	database.DB.Where("phone = ?", "+998909998877").First(&student)
	if student.IsPlatformAdmin {
		t.Error("a regular account became an admin")
	}
}

func TestPostgresTablesHaveRowLevelSecurity(t *testing.T) {
	setupTestApp(t)
	requirePostgres(t)
	var tables, open int64
	database.DB.Raw("SELECT count(*) FROM pg_tables WHERE schemaname = current_schema()").Scan(&tables)
	database.DB.Raw("SELECT count(*) FROM pg_tables WHERE schemaname = current_schema() AND NOT rowsecurity").Scan(&open)
	if tables == 0 || open != 0 {
		t.Errorf("%d of %d tables are open to Supabase's Data API", open, tables)
	}
}
