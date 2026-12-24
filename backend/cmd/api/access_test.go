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

// everyone logs in one user of each kind. The outsider has registered an organization the
// way anyone can: nobody has approved it, yet its owner already has a staff role.
func everyone(t *testing.T, router *gin.Engine) map[string]string {
	t.Helper()
	tokens := map[string]string{}
	for who, login := range map[string][2]string{
		"admin":   {"+998901234567", "admin123"},
		"owner":   {"+998902223344", "owner123"},
		"teacher": {"+998901112233", "teacher123"},
		"student": {"+998909998877", "student123"},
	} {
		tokens[who], _, _ = loginTestUser(t, router, login[0], login[1])
	}
	resp := performJSON(router, http.MethodPost, "/api/auth/register-organization/", map[string]interface{}{
		"full_name": "Begona Direktor", "phone": "+998935550011", "password": "parol-12345",
		"center": map[string]interface{}{"name": "Begona markaz"},
	}, "")
	if resp.Code != http.StatusCreated {
		t.Fatalf("register an organization: got %d: %s", resp.Code, resp.Body.String())
	}
	tokens["outsider"] = decode[struct{ Token string }](t, resp.Body.Bytes()).Token
	return tokens
}

// noCenter holds content without a center, which only admins may change.
type noCenter struct {
	exam       uint // an olympiad of the platform itself
	inExam     uint // a question in that olympiad
	inCenter   uint // a question that an admin put into center 1's olympiad
	sharedBank uint // a question in no olympiad
}

func addContentWithoutCenter(t *testing.T) noCenter {
	t.Helper()
	exam := models.Olympiad{Title: "Platforma olimpiadasi", Status: "active"}
	if err := database.DB.Create(&exam).Error; err != nil {
		t.Fatal(err)
	}
	centerExam := uint(1)
	add := func(olympiadID *uint) uint {
		q := models.Question{Text: "Markazsiz savol", OlympiadID: olympiadID, CorrectAnswer: "maxfiy-javob", Explanation: "maxfiy-izoh"}
		if err := database.DB.Create(&q).Error; err != nil {
			t.Fatal(err)
		}
		return q.ID
	}
	return noCenter{exam: exam.ID, inExam: add(&exam.ID), inCenter: add(&centerExam), sharedBank: add(nil)}
}

func showsAnswers(body string) bool {
	return strings.Contains(body, "correct_answer") || strings.Contains(body, "correct_text") || strings.Contains(body, "explanation")
}

func setExamStatus(t *testing.T, status string) {
	t.Helper()
	if err := database.DB.Model(&models.Olympiad{}).Where("id = ?", 1).Update("status", status).Error; err != nil {
		t.Fatal(err)
	}
}

func TestOnlyTheCentersStaffSeeExamAnswers(t *testing.T) {
	router, _ := setupTestApp(t)
	tokens := everyone(t, router)
	other := addContentWithoutCenter(t)

	check := func(exam uint, managers ...string) {
		t.Helper()
		for who, token := range tokens {
			manages := strings.Contains(strings.Join(managers, " "), who)
			for _, query := range []string{"", "?q=0"} {
				resp := performJSON(router, http.MethodGet, fmt.Sprintf("/api/olympiads/%d/questions/%s", exam, query), nil, token)
				if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"text"`) {
					t.Errorf("%s, olympiad %d%s: got %d without questions: %s", who, exam, query, resp.Code, resp.Body.String())
				}
				if got := showsAnswers(resp.Body.String()); got != manages {
					t.Errorf("%s, olympiad %d%s: answers shown: %v, want %v", who, exam, query, got, manages)
				}
			}
		}
	}
	check(1, "admin", "owner", "teacher")
	check(other.exam, "admin")

	// Approval lets an organization work, but not on the exams of others.
	if resp := performJSON(router, http.MethodPost, "/api/admin/centers/2/approve/", nil, tokens["admin"]); resp.Code != http.StatusOK {
		t.Fatalf("approve: got %d: %s", resp.Code, resp.Body.String())
	}
	check(1, "admin", "owner", "teacher")

	setExamStatus(t, "draft")
	for who, want := range map[string]int{"admin": 200, "owner": 200, "teacher": 200, "student": 403, "outsider": 403} {
		if resp := performJSON(router, http.MethodGet, "/api/olympiads/1/questions/", nil, tokens[who]); resp.Code != want {
			t.Errorf("%s, draft olympiad: got %d, want %d", who, resp.Code, want)
		}
	}
}

func TestQuestionBankIsLimitedToOwnCenters(t *testing.T) {
	router, _ := setupTestApp(t)
	tokens := everyone(t, router)
	other := addContentWithoutCenter(t)

	list := func(who, query string) (int, string) {
		resp := performJSON(router, http.MethodGet, "/api/questions/"+query, nil, tokens[who])
		if resp.Code != http.StatusOK {
			return resp.Code, ""
		}
		return resp.Code, fmt.Sprint(decode[[]struct{ ID uint }](t, resp.Body.Bytes()))
	}
	ownCenter := fmt.Sprintf("[{%d} {%d} {1} {2} {3} {4} {5}]", other.inCenter, other.sharedBank)
	for _, tc := range []struct {
		who, query string
		code       int
		want       string
	}{
		{"outsider", "", 200, fmt.Sprintf("[{%d}]", other.sharedBank)},
		{"outsider", "?olympiad=1", 200, "[]"},
		{"outsider", fmt.Sprintf("?olympiad=%d", other.exam), 200, "[]"},
		{"outsider", "?center=1", 403, ""},
		{"outsider", "?center=%2B1", 400, ""}, // "+1": not an ID for us, but it is for the database
		{"outsider", "?center=abc", 400, ""},
		{"teacher", "", 200, ownCenter},
		{"teacher", "?center=1", 200, "[{1} {2} {3} {4} {5}]"},
		{"admin", "", 200, fmt.Sprintf("[{%d} {%d} {%d} {1} {2} {3} {4} {5}]", other.inExam, other.inCenter, other.sharedBank)},
		{"student", "", 403, ""},
	} {
		if code, got := list(tc.who, tc.query); code != tc.code || got != tc.want {
			t.Errorf("%s lists %q: got %d %s, want %d %s", tc.who, tc.query, code, got, tc.code, tc.want)
		}
	}

	// Saving a question returns it with its answer, so an empty change must be refused too.
	for _, tc := range []struct {
		id      uint
		editors string
	}{
		{1, "admin owner teacher"},
		{other.inCenter, "admin owner teacher"},
		{other.inExam, "admin"},
		{other.sharedBank, "admin"},
	} {
		path := fmt.Sprintf("/api/questions/%d/", tc.id)
		for who, token := range tokens {
			resp := performJSON(router, http.MethodPatch, path, map[string]string{}, token)
			if edits := strings.Contains(tc.editors, who); edits != (resp.Code == http.StatusOK) || edits != showsAnswers(resp.Body.String()) {
				t.Errorf("%s edits question %d: got %d, allowed: %v: %s", who, tc.id, resp.Code, edits, resp.Body.String())
			}
			if strings.Contains(tc.editors, who) {
				continue
			}
			if resp := performJSON(router, http.MethodDelete, path, nil, token); resp.Code != http.StatusForbidden {
				t.Errorf("%s deletes question %d: got %d, want 403", who, tc.id, resp.Code)
			}
		}
	}
}

func TestQuestionsCannotBeTakenFromOthers(t *testing.T) {
	router, _ := setupTestApp(t)
	tokens := everyone(t, router)
	other := addContentWithoutCenter(t)

	type olympiad struct {
		ID          uint
		Center      uint
		QuestionIDs []uint `json:"question_ids"`
	}
	create := func(who string, ids ...uint) (int, olympiad) {
		resp := performJSON(router, http.MethodPost, "/api/olympiads/", map[string]interface{}{"title": "Yangi", "question_ids": ids}, tokens[who])
		return resp.Code, decode[olympiad](t, resp.Body.Bytes())
	}
	addQuestion := func(who string, fields map[string]interface{}) (int, uint, uint) {
		fields["text"], fields["correct_text"] = "Yangi savol", "javob"
		resp := performJSON(router, http.MethodPost, "/api/questions/", fields, tokens[who])
		q := decode[struct{ ID, Center uint }](t, resp.Body.Bytes())
		return resp.Code, q.ID, q.Center
	}
	save := func(who string, olympiadID uint, ids ...uint) (int, olympiad) {
		resp := performJSON(router, http.MethodPatch, fmt.Sprintf("/api/olympiads/%d/", olympiadID), map[string]interface{}{"title": "O'zgardi", "question_ids": ids}, tokens[who])
		return resp.Code, decode[olympiad](t, resp.Body.Bytes())
	}
	olympiadOf := func(questionID uint) uint {
		var q models.Question
		if err := database.DB.First(&q, questionID).Error; err != nil {
			t.Fatal(err)
		}
		if q.OlympiadID == nil {
			return 0
		}
		return *q.OlympiadID
	}

	// What an outsider creates without naming a center belongs to their own.
	code, own := create("outsider")
	if code != http.StatusCreated || own.Center != 2 {
		t.Fatalf("create an olympiad: got %d for center %d, want 201 for center 2", code, own.Center)
	}
	code, first, center := addQuestion("outsider", map[string]interface{}{})
	if code != http.StatusCreated || center != 2 {
		t.Fatalf("create a question: got %d for center %d, want 201 for center 2", code, center)
	}
	_, second, _ := addQuestion("outsider", map[string]interface{}{})

	olympiadsBefore := countRows(t, &models.Olympiad{})
	for _, foreign := range []uint{1, other.inExam, other.inCenter, other.sharedBank} {
		before := olympiadOf(foreign)
		if code, _ := create("outsider", first, foreign); code != http.StatusForbidden {
			t.Errorf("a new olympiad with question %d: got %d, want 403", foreign, code)
		}
		if code, _ := save("outsider", own.ID, first, foreign); code != http.StatusForbidden {
			t.Errorf("adding question %d to an olympiad: got %d, want 403", foreign, code)
		}
		if after := olympiadOf(foreign); after != before {
			t.Errorf("question %d was moved from olympiad %d to %d", foreign, before, after)
		}
	}
	var unchanged models.Olympiad
	database.DB.First(&unchanged, own.ID)
	if n := countRows(t, &models.Olympiad{}); n != olympiadsBefore || unchanged.Title != "Yangi" {
		t.Errorf("a refused request still saved something: %d olympiads, want %d; title %q", n, olympiadsBefore, unchanged.Title)
	}

	// Own questions keep the order of the request, and deleted ones are skipped as before.
	if code, got := save("outsider", own.ID, second, 9999, first); code != http.StatusOK || fmt.Sprint(got.QuestionIDs) != fmt.Sprint([]uint{second, first}) {
		t.Errorf("own questions: got %d %v, want [%d %d]", code, got.QuestionIDs, second, first)
	}
	if code, got := create("admin", other.sharedBank, 1); code != http.StatusCreated || fmt.Sprint(got.QuestionIDs) != fmt.Sprint([]uint{other.sharedBank, 1}) {
		t.Errorf("an admin uses any question: got %d %v", code, got.QuestionIDs)
	}

	// An admin may lend a question. The olympiad's staff can then save the olympiad again.
	for _, step := range []struct {
		who  string
		want int
	}{{"teacher", 403}, {"admin", 200}, {"teacher", 200}} {
		if code, _ := save(step.who, 1, 2, first); code != step.want {
			t.Errorf("%s saves olympiad 1 with a question of center 2: got %d, want %d", step.who, code, step.want)
		}
	}
	if code, _ := create("teacher", first); code != http.StatusForbidden {
		t.Errorf("a lent question in another olympiad: got %d, want 403", code)
	}

	for who, want := range map[string]int{"outsider": 403, "teacher": 403, "admin": 201} {
		if code, _, _ := addQuestion(who, map[string]interface{}{"olympiad": other.exam}); code != want {
			t.Errorf("%s adds a question to the platform's olympiad: got %d, want %d", who, code, want)
		}
	}
}

func TestOnlyAdminsManagePlatformOlympiads(t *testing.T) {
	router, _ := setupTestApp(t)
	tokens := everyone(t, router)
	other := addContentWithoutCenter(t)
	path := fmt.Sprintf("/api/olympiads/%d/", other.exam)

	// Finishing an olympiad opens its answers in practice, so this protects them as well.
	actions := []struct {
		method, path string
		code         int
	}{
		{http.MethodPatch, path, 200},
		{http.MethodPost, path + "deactivate/", 200},
		{http.MethodPost, path + "publish/", 200},
		{http.MethodPost, path + "finish/", 200},
		{http.MethodDelete, path, 204},
	}
	for _, who := range []string{"outsider", "teacher", "admin"} {
		for _, action := range actions {
			want := http.StatusForbidden
			if who == "admin" {
				want = action.code
			}
			if resp := performJSON(router, action.method, action.path, map[string]string{"title": "Yangi nom"}, tokens[who]); resp.Code != want {
				t.Errorf("%s: %s %s: got %d, want %d", who, action.method, action.path, resp.Code, want)
			}
		}
	}

	// A teacher whose center has let them go keeps the role, but has nowhere to create.
	if err := database.DB.Model(&models.CenterMembership{}).Where("user_id = ?", 3).Update("status", "rejected").Error; err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]map[string]string{"/api/olympiads/": {"title": "Yangi"}, "/api/questions/": {"text": "Yangi"}} {
		if resp := performJSON(router, http.MethodPost, path, body, tokens["teacher"]); resp.Code != http.StatusForbidden {
			t.Errorf("a teacher without a center: POST %s: got %d, want 403", path, resp.Code)
		}
	}
}

func TestResultsOfOthersAreOnlyForTheCentersStaff(t *testing.T) {
	router, _ := setupTestApp(t)
	tokens := everyone(t, router)

	resp := performJSON(router, http.MethodPost, "/api/attempts/", map[string]interface{}{
		"olympiad": 1, "answers": map[string]int{"1": 0},
	}, tokens["student"])
	if resp.Code != http.StatusCreated {
		t.Fatalf("submit: got %d: %s", resp.Code, resp.Body.String())
	}
	// The leaderboard shows the ID of every attempt.
	path := fmt.Sprintf("/api/attempts/%d/", decode[struct{ ID uint }](t, resp.Body.Bytes()).ID)

	for who, want := range map[string]int{"student": 200, "admin": 200, "owner": 200, "teacher": 200, "outsider": 403} {
		resp := performJSON(router, http.MethodGet, path, nil, tokens[who])
		if resp.Code != want {
			t.Errorf("%s opens the student's result: got %d, want %d", who, resp.Code, want)
		}
		if who != "student" && showsAnswers(resp.Body.String()) != (want == http.StatusOK) {
			t.Errorf("%s opens the student's result: wrong content: %s", who, resp.Body.String())
		}
	}
}

func TestOutsidersCannotTouchSessionsAndResults(t *testing.T) {
	router, _ := setupTestApp(t)
	tokens := everyone(t, router)

	session := models.TestSession{UserID: 4, OlympiadID: 1, Status: "active"}
	attempt := models.TestAttempt{UserID: 4, OlympiadID: 1, Status: "submitted", Score: 60}
	for _, row := range []interface{}{&session, &attempt} {
		if err := database.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	work := map[string]interface{}{
		"attempt_id": attempt.ID, "question_id": 1, "language_id": 71, "source_code": "x", "text": "x", "audio_url": "x",
	}
	watch := map[string]interface{}{"session_id": session.ID, "reason": "sinov"}
	for _, who := range []string{"outsider", "teacher"} {
		for _, tc := range []struct {
			path string
			body map[string]interface{}
			code int
		}{
			{"/api/attempts/code/submit/", work, 201},
			{"/api/attempts/essay/submit/", work, 201},
			{"/api/attempts/speaking/submit/", work, 201},
			{"/api/attempts/session/evidence/", watch, 201},
			{"/api/attempts/session/terminate/", watch, 200},
		} {
			want := tc.code
			if who == "outsider" {
				want = http.StatusForbidden
			}
			if resp := performJSON(router, http.MethodPost, tc.path, tc.body, tokens[who]); resp.Code != want {
				t.Errorf("%s: %s: got %d, want %d: %s", who, tc.path, resp.Code, want, resp.Body.String())
			}
		}
		if who == "outsider" {
			database.DB.First(&session, session.ID)
			if n := countRows(t, &models.EvidenceSnapshot{}); session.Status != "active" || n != 0 {
				t.Errorf("an outsider changed the exam: session %q, %d pieces of evidence", session.Status, n)
			}
		}
	}

	for _, tc := range []struct {
		who, query string
		code       int
		attempts   string
	}{
		{"outsider", "", 200, `"total_attempts":0`},
		{"outsider", "?center=1", 403, ""},
		{"outsider", "?center=abc", 400, ""},
		{"teacher", "?center=1", 200, `"total_attempts":1`},
	} {
		resp := performJSON(router, http.MethodGet, "/api/manager/stats/"+tc.query, nil, tokens[tc.who])
		if resp.Code != tc.code || !strings.Contains(resp.Body.String(), tc.attempts) {
			t.Errorf("%s: statistics %q: got %d %s, want %d %s", tc.who, tc.query, resp.Code, resp.Body.String(), tc.code, tc.attempts)
		}
	}
}
