package main

import (
	"fmt"
	"net/http"
	"olympy-backend-go/internal/database"
	"olympy-backend-go/internal/models"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type practiceQuestion struct{ ID uint }

// practiceIDs lists the ids of the practice questions a user gets, and checks that the
// list never carries an answer.
func practiceIDs(t *testing.T, router *gin.Engine, query, token string) string {
	t.Helper()
	list := performJSON(router, http.MethodGet, "/api/practice/questions/"+query, nil, token)
	start := performJSON(router, http.MethodPost, "/api/practice/start/", nil, token)
	if list.Code != http.StatusOK || start.Code != http.StatusOK {
		t.Fatalf("expected 200 and 200, got %d and %d", list.Code, start.Code)
	}
	for _, body := range []string{list.Body.String(), start.Body.String()} {
		for _, field := range []string{"correct_answer", "correct_text", "explanation"} {
			if strings.Contains(body, field) {
				t.Errorf("the question list contains %q: %s", field, body)
			}
		}
	}
	listed := decode[[]practiceQuestion](t, list.Body.Bytes())
	started := decode[struct{ Questions []practiceQuestion }](t, start.Body.Bytes()).Questions
	if query == "" && fmt.Sprint(listed) != fmt.Sprint(started) {
		t.Errorf("the list has %v, a started practice has %v", listed, started)
	}
	return fmt.Sprint(listed)
}

func TestPracticeNeedsALogin(t *testing.T) {
	router, _ := setupTestApp(t)
	answer := map[string]interface{}{"question_id": 1, "selected_answer": "7"}
	for _, tc := range []struct {
		method, path string
		body         interface{}
	}{
		{http.MethodGet, "/api/practice/questions/", nil},
		{http.MethodPost, "/api/practice/start/", nil},
		{http.MethodPost, "/api/practice/submit/", answer},
	} {
		if resp := performJSON(router, tc.method, tc.path, tc.body, ""); resp.Code != http.StatusUnauthorized {
			t.Errorf("%s without a login: got %d, want 401: %s", tc.path, resp.Code, resp.Body.String())
		}
	}
}

func TestPracticeKeepsExamQuestionsSecret(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")

	// Center 1 is the student's own center, center 2 is not.
	foreign := models.EducationCenter{Name: "Boshqa markaz", Slug: "boshqa", OwnerID: 1, Status: "approved"}
	if err := database.DB.Create(&foreign).Error; err != nil {
		t.Fatal(err)
	}
	foreignExam := models.Olympiad{Title: "Boshqa", CenterID: &foreign.ID, Status: "finished"}
	if err := database.DB.Create(&foreignExam).Error; err != nil {
		t.Fatal(err)
	}
	own := uint(1)
	rows := []*models.Question{
		{Text: "Markaz bankidagi savol", CenterID: &own},
		{Text: "Boshqa markaz savoli", CenterID: &foreign.ID, OlympiadID: &foreignExam.ID},
		{Text: "Umumiy savol"},
	}
	for _, q := range rows {
		q.Subject, q.CorrectAnswer, q.Explanation = "Matematika", "maxfiy-javob", "maxfiy-izoh"
		if err := database.DB.Create(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	bank, foreignQuestion, shared := rows[0].ID, rows[1].ID, rows[2].ID

	submit := func(id uint, answer string) (int, string) {
		resp := performJSON(router, http.MethodPost, "/api/practice/submit/", map[string]interface{}{
			"question_id": id, "selected_answer": answer,
		}, student)
		return resp.Code, resp.Body.String()
	}

	// Questions 1-5 are in olympiad 1.
	for _, status := range []string{"active", "draft"} {
		if err := database.DB.Model(&models.Olympiad{}).Where("id = ?", 1).Update("status", status).Error; err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{"", "?subject=Matematika"} {
			if got, want := practiceIDs(t, router, query, student), fmt.Sprintf("[{%d}]", shared); got != want {
				t.Errorf("%s exam, %q: got %s, want only the shared question %s", status, query, got, want)
			}
		}
		for _, id := range []uint{1, bank, foreignQuestion} {
			if code, body := submit(id, "7"); code != http.StatusNotFound || strings.Contains(body, "correct") {
				t.Errorf("%s exam, question %d: got %d %s, want 404 without the answer", status, id, code, body)
			}
		}
	}

	if err := database.DB.Model(&models.Olympiad{}).Where("id = ?", 1).Update("status", "finished").Error; err != nil {
		t.Fatal(err)
	}
	if got, want := practiceIDs(t, router, "", student), fmt.Sprintf("[{1} {2} {3} {4} {5} {%d}]", shared); got != want {
		t.Errorf("finished exam: got %s, want %s", got, want)
	}
	code, body := submit(1, "7")
	if code != http.StatusOK || !strings.Contains(body, `"is_correct":true`) || !strings.Contains(body, `"correct_answer":"7"`) {
		t.Errorf("answer to a finished exam's question: got %d %s", code, body)
	}
	if code, body := submit(foreignQuestion, "7"); code != http.StatusNotFound {
		t.Errorf("another center's question: got %d %s, want 404", code, body)
	}
}

func TestDailyQuestionHidesItsAnswer(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")

	resp := performJSON(router, http.MethodGet, "/api/daily-question/", nil, "")
	body := resp.Body.String()
	if resp.Code != http.StatusOK || !strings.Contains(body, `"options"`) {
		t.Fatalf("got %d: %s", resp.Code, body)
	}
	if strings.Contains(body, "correct_answer") || strings.Contains(body, "explanation") {
		t.Errorf("the public question contains its answer: %s", body)
	}

	resp = performJSON(router, http.MethodPost, "/api/daily-question/answer/", map[string]interface{}{
		"daily_question_id": 1, "answer": "30",
	}, student)
	if body := resp.Body.String(); !strings.Contains(body, `"is_correct":true`) || !strings.Contains(body, "200 * 0.15 = 30") {
		t.Errorf("after answering: got %d %s, want the explanation", resp.Code, body)
	}
}
