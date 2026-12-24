package handlers

import (
	"fmt"
	"net/http"
	"olympy-backend-go/internal/database"
	"olympy-backend-go/internal/models"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type CreateOlympiadRequest struct {
	Title                   string        `json:"title" binding:"required"`
	Description             string        `json:"description"`
	Center                  interface{}   `json:"center"`
	CenterID                interface{}   `json:"center_id"`
	Subject                 string        `json:"subject"`
	SubjectID               interface{}   `json:"subject_id"`
	EventType               string        `json:"event_type"`
	TestType                string        `json:"test_type"`
	TestLevel               string        `json:"test_level"`
	ExamFormat              string        `json:"exam_format"`
	DurationMinutes         int           `json:"duration_minutes"`
	Duration                int           `json:"duration"`
	PassingScore            int           `json:"passing_score"`
	Status                  string        `json:"status"`
	StartDatetime           string        `json:"start_datetime"`
	StartTime               *time.Time    `json:"start_time"`
	EndTime                 *time.Time    `json:"end_time"`
	QuestionIDs             []interface{} `json:"question_ids"`
	CameraProctoringEnabled bool          `json:"camera_proctoring_enabled"`
	VoiceProctoringEnabled  bool          `json:"voice_proctoring_enabled"`
}

type CreateSubjectRequest struct {
	Name string `json:"name" binding:"required"`
	Icon string `json:"icon"`
}

func ListOlympiads(c *gin.Context) {
	var olympiads []models.Olympiad
	query := database.DB.Preload("Center").Preload("Subject")

	if center := c.Query("center"); center != "" {
		query = query.Where("center_id = ?", center)
	}
	if c.Query("all") != "true" {
		query = query.Where("status IN ?", []string{"active", "published", "finished", "draft"})
	}

	query.Order("id DESC").Find(&olympiads)
	out := make([]gin.H, 0, len(olympiads))
	for _, o := range olympiads {
		out = append(out, SerializeOlympiad(o))
	}
	c.JSON(http.StatusOK, out)
}

func GetOlympiad(c *gin.Context) {
	id := c.Param("id")
	var olympiad models.Olympiad
	if err := database.DB.Preload("Center").Preload("Subject").First(&olympiad, "id = ?", id).Error; err != nil {
		jsonError(c, http.StatusNotFound, "Olimpiada topilmadi")
		return
	}
	c.JSON(http.StatusOK, SerializeOlympiad(olympiad))
}

func GetOlympiadQuestions(c *gin.Context) {
	olympiadID := c.Param("id")
	var olympiad models.Olympiad
	if err := database.DB.First(&olympiad, "id = ?", olympiadID).Error; err != nil {
		jsonError(c, http.StatusNotFound, "Olimpiada topilmadi")
		return
	}

	// Staff of other centers take part like everyone else, without the answers.
	isStaff := userIsStaff(c) && canManageOlympiad(c, olympiad)
	if olympiad.Status == "draft" && !isStaff {
		jsonError(c, http.StatusForbidden, "Ushbu olimpiada hali faollashtirilmagan")
		return
	}

	var questions []models.Question
	database.DB.Where("olympiad_id = ?", olympiad.ID).Order(`"order" ASC, id ASC`).Find(&questions)

	now := time.Now().UTC()

	// Ensure a TestSession exists when an authenticated user loads exam questions
	var sessionResp gin.H
	if userID, exists := currentUserID(c); exists {
		var session models.TestSession
		err := database.DB.Where("user_id = ? AND olympiad_id = ?", userID, olympiad.ID).First(&session).Error
		if err != nil {
			qOrder := make(models.StringArray, 0, len(questions))
			for _, q := range questions {
				qOrder = append(qOrder, fmt.Sprintf("%d", q.ID))
			}
			session = models.TestSession{
				UserID:        userID,
				OlympiadID:    olympiad.ID,
				Status:        "active",
				QuestionOrder: qOrder,
				StartedAt:     now,
				LastPingAt:    &now,
			}
			database.DB.Create(&session)
		}

		dur := olympiad.DurationMinutes
		if dur <= 0 {
			dur = 60
		}
		expiresAt := session.StartedAt.Add(time.Duration(dur)*time.Minute + time.Duration(session.PausedSeconds)*time.Second)
		sessionResp = gin.H{
			"id":         session.ID,
			"status":     session.Status,
			"started_at": session.StartedAt.UTC().Format(time.RFC3339),
			"expires_at": expiresAt.UTC().Format(time.RFC3339),
			"server_now": now.Format(time.RFC3339),
		}
		if session.Status == "pending_review" {
			c.JSON(http.StatusOK, gin.H{
				"status":  "pending_review",
				"session": sessionResp,
			})
			return
		}
		if session.Status == "disqualified" || session.Status == "removed" {
			c.JSON(http.StatusForbidden, gin.H{
				"detail":  "Sizning ishtirokingiz bekor qilindi",
				"removed": true,
			})
			return
		}
	}

	total := len(questions)
	qIdxParam := c.Query("q")
	if qIdxParam != "" {
		idx, err := strconv.Atoi(qIdxParam)
		if err != nil || idx < 0 || idx >= total {
			c.JSON(http.StatusOK, gin.H{
				"questions":       []gin.H{},
				"question_index":  idx,
				"total_questions": total,
				"session":         sessionResp,
			})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"questions":       []gin.H{SerializeQuestion(questions[idx], isStaff)},
			"question_index":  idx,
			"total_questions": total,
			"session":         sessionResp,
		})
		return
	}

	out := make([]gin.H, 0, total)
	for _, q := range questions {
		out = append(out, SerializeQuestion(q, isStaff))
	}
	c.JSON(http.StatusOK, gin.H{
		"questions":       out,
		"total_questions": total,
		"session":         sessionResp,
	})
}

func CreateOlympiad(c *gin.Context) {
	if !userIsStaff(c) {
		jsonError(c, http.StatusForbidden, "Olimpiada yaratish uchun o'qituvchi yoki markaz boshqaruvchisi huquqi talab qilinadi")
		return
	}

	var req CreateOlympiadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonError(c, http.StatusBadRequest, "Nom majburiy")
		return
	}

	var centerPtr *uint
	if cid, ok := parseFlexUint(req.CenterID); ok {
		centerPtr = &cid
	} else if cid, ok := parseFlexUint(req.Center); ok {
		centerPtr = &cid
	}
	if centerPtr != nil && !canManageCenter(c, *centerPtr, true) {
		jsonError(c, http.StatusForbidden, "Ushbu markazda olimpiada yaratish huquqingiz yo'q")
		return
	}
	if centerPtr == nil && !currentUserIsAdmin(c) {
		if centerPtr = ownCenterID(c); centerPtr == nil {
			jsonError(c, http.StatusForbidden, "Olimpiada yaratish uchun markaz xodimi bo'lishingiz kerak")
			return
		}
	}
	questionIDs, ok := questionsToAttach(c, req.QuestionIDs, 0)
	if !ok {
		return
	}

	var subjectPtr *uint
	if sid, ok := parseFlexUint(req.SubjectID); ok {
		subjectPtr = &sid
	}

	duration := req.DurationMinutes
	if duration <= 0 {
		duration = req.Duration
	}
	if duration <= 0 {
		duration = 60
	}
	passing := req.PassingScore
	if passing <= 0 {
		passing = 60
	}
	status := normalizeOlympiadStatus(req.Status)
	eventType := strings.TrimSpace(req.EventType)
	if eventType == "" {
		eventType = "olympiad"
	}

	startTime := req.StartTime
	if startTime == nil && req.StartDatetime != "" {
		if parsed, err := time.Parse(time.RFC3339, req.StartDatetime); err == nil {
			startTime = &parsed
		}
	}
	if startTime == nil {
		now := time.Now()
		startTime = &now
	}

	olympiad := models.Olympiad{
		Title:                   req.Title,
		Description:             req.Description,
		CenterID:                centerPtr,
		SubjectID:               subjectPtr,
		SubjectName:             req.Subject,
		EventType:               eventType,
		TestType:                req.TestType,
		TestLevel:               req.TestLevel,
		ExamFormat:              req.ExamFormat,
		CameraProctoringEnabled: req.CameraProctoringEnabled,
		VoiceProctoringEnabled:  req.VoiceProctoringEnabled,
		DurationMinutes:         duration,
		PassingScore:            passing,
		Status:                  status,
		IsPublic:                eventType == "olympiad",
		StartTime:               startTime,
		EndTime:                 req.EndTime,
	}

	if err := database.DB.Create(&olympiad).Error; err != nil {
		jsonError(c, http.StatusInternalServerError, "Olimpiadani saqlashda xatolik")
		return
	}

	attachQuestions(olympiad.ID, questionIDs)

	database.DB.Preload("Center").Preload("Subject").First(&olympiad, olympiad.ID)
	c.JSON(http.StatusCreated, SerializeOlympiad(olympiad))
}

// canManageOlympiad reports whether the caller works in the olympiad's center. An olympiad
// without a center belongs to the platform, so only admins manage it.
func canManageOlympiad(c *gin.Context, olympiad models.Olympiad) bool {
	if currentUserIsAdmin(c) {
		return true
	}
	return olympiad.CenterID != nil && canManageCenter(c, *olympiad.CenterID, true)
}

func canManageOlympiadID(c *gin.Context, olympiadID uint) bool {
	var olympiad models.Olympiad // stays without a center if it is not found
	database.DB.Select("id, center_id").First(&olympiad, olympiadID)
	return canManageOlympiad(c, olympiad)
}

// questionsToAttach returns the listed questions that exist. Attaching moves a question and
// shows its answer to the olympiad's staff, so each one must be the caller's own or be in this
// olympiad already. Otherwise it answers the request with an error and returns false.
func questionsToAttach(c *gin.Context, rawIDs []interface{}, olympiadID uint) ([]uint, bool) {
	listed := make([]uint, 0, len(rawIDs))
	for _, raw := range rawIDs {
		if id, ok := parseFlexUint(raw); ok {
			listed = append(listed, id)
		}
	}
	if len(listed) == 0 {
		return nil, true
	}

	var existing, allowed []uint
	find := func(ids *[]uint, query *gorm.DB) error {
		return query.Model(&models.Question{}).Where("id IN ?", listed).Pluck("id", ids).Error
	}
	err := find(&existing, database.DB)
	if err == nil {
		err = find(&allowed, database.DB.Where(ownQuestions(c).Or("olympiad_id = ?", olympiadID)))
	}
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Savollarni tekshirishda xatolik")
		return nil, false
	}
	if len(allowed) != len(existing) {
		jsonError(c, http.StatusForbidden, "Tanlangan savollardan foydalanish huquqingiz yo'q")
		return nil, false
	}
	return slices.DeleteFunc(listed, func(id uint) bool { return !slices.Contains(allowed, id) }), true
}

func attachQuestions(olympiadID uint, questionIDs []uint) {
	for idx, id := range questionIDs {
		database.DB.Model(&models.Question{}).Where("id = ?", id).Updates(map[string]interface{}{
			"olympiad_id": olympiadID,
			"order":       idx + 1,
		})
	}
}

func UpdateOlympiad(c *gin.Context) {
	if !userIsStaff(c) {
		jsonError(c, http.StatusForbidden, "Ruxsat berilmagan")
		return
	}
	id := c.Param("id")
	var olympiad models.Olympiad
	if err := database.DB.First(&olympiad, "id = ?", id).Error; err != nil {
		jsonError(c, http.StatusNotFound, "Olimpiada topilmadi")
		return
	}
	if !canManageOlympiad(c, olympiad) {
		jsonError(c, http.StatusForbidden, "Ushbu olimpiadani tahrirlash huquqingiz yo'q")
		return
	}

	var raw map[string]interface{}
	if err := c.ShouldBindJSON(&raw); err != nil {
		jsonError(c, http.StatusBadRequest, "Noto'g'ri ma'lumot")
		return
	}
	rawQuestionIDs, _ := raw["question_ids"].([]interface{})
	questionIDs, ok := questionsToAttach(c, rawQuestionIDs, olympiad.ID)
	if !ok {
		return
	}

	updates := map[string]interface{}{}
	for _, key := range []string{"title", "description", "test_level", "test_type", "exam_format", "duration_minutes", "passing_score", "camera_proctoring_enabled", "voice_proctoring_enabled"} {
		if v, ok := raw[key]; ok {
			updates[key] = v
		}
	}
	if v, ok := raw["subject"].(string); ok && v != "" {
		updates["subject_name"] = v
	}
	if v, ok := raw["status"].(string); ok && v != "" {
		updates["status"] = normalizeOlympiadStatus(v)
	}
	if len(updates) > 0 {
		database.DB.Model(&olympiad).Updates(updates)
	}

	attachQuestions(olympiad.ID, questionIDs)

	database.DB.Preload("Center").Preload("Subject").First(&olympiad, olympiad.ID)
	c.JSON(http.StatusOK, SerializeOlympiad(olympiad))
}

func DeleteOlympiad(c *gin.Context) {
	if !userIsStaff(c) {
		jsonError(c, http.StatusForbidden, "Ruxsat berilmagan")
		return
	}
	id := c.Param("id")
	var olympiad models.Olympiad
	if err := database.DB.First(&olympiad, "id = ?", id).Error; err != nil {
		jsonError(c, http.StatusNotFound, "Olimpiada topilmadi")
		return
	}
	if !canManageOlympiad(c, olympiad) {
		jsonError(c, http.StatusForbidden, "Ushbu olimpiadani o'chirish huquqingiz yo'q")
		return
	}
	if err := database.DB.Delete(&olympiad).Error; err != nil {
		jsonError(c, http.StatusInternalServerError, "Olimpiadani o'chirishda xatolik")
		return
	}
	c.JSON(http.StatusNoContent, nil)
}

func setOlympiadStatus(c *gin.Context, status string, msg string) {
	if !userIsStaff(c) {
		jsonError(c, http.StatusForbidden, "Ruxsat berilmagan")
		return
	}
	id := c.Param("id")
	var olympiad models.Olympiad
	if err := database.DB.First(&olympiad, "id = ?", id).Error; err != nil {
		jsonError(c, http.StatusNotFound, "Olimpiada topilmadi")
		return
	}
	if !canManageOlympiad(c, olympiad) {
		jsonError(c, http.StatusForbidden, "Ushbu olimpiada holatini o'zgartirish huquqingiz yo'q")
		return
	}
	olympiad.Status = status
	if err := database.DB.Save(&olympiad).Error; err != nil {
		jsonError(c, http.StatusInternalServerError, "Holatni saqlashda xatolik")
		return
	}
	database.DB.Preload("Center").Preload("Subject").First(&olympiad, "id = ?", id)
	c.JSON(http.StatusOK, gin.H{"message": msg, "olympiad": SerializeOlympiad(olympiad)})
}

func PublishOlympiad(c *gin.Context) {
	setOlympiadStatus(c, "active", "Olimpiada faollashtirildi")
}

func DeactivateOlympiad(c *gin.Context) {
	setOlympiadStatus(c, "draft", "Olimpiada nofaol qilindi")
}

func FinishOlympiad(c *gin.Context) {
	setOlympiadStatus(c, "finished", "Olimpiada yakunlandi")
}

func ListSubjects(c *gin.Context) {
	var subjects []models.Subject
	database.DB.Order("id").Find(&subjects)
	c.JSON(http.StatusOK, subjects)
}

func CreateSubject(c *gin.Context) {
	if !userIsStaff(c) {
		jsonError(c, http.StatusForbidden, "Fan qo'shish uchun xodim huquqi talab qilinadi")
		return
	}
	var req CreateSubjectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonError(c, http.StatusBadRequest, "Fan nomi majburiy")
		return
	}

	subject := models.Subject{
		Name: req.Name,
		Slug: slugify(req.Name),
		Icon: req.Icon,
	}

	if err := database.DB.Create(&subject).Error; err != nil {
		jsonError(c, http.StatusInternalServerError, "Fanni saqlashda xatolik")
		return
	}

	c.JSON(http.StatusCreated, subject)
}

func GetOlympiadStats(c *gin.Context) {
	id := c.Param("id")

	var totalAttempts, passedAttempts int64
	database.DB.Model(&models.TestAttempt{}).Where("olympiad_id = ? AND status = 'submitted'", id).Count(&totalAttempts)
	database.DB.Model(&models.TestAttempt{}).Where("olympiad_id = ? AND is_passed = ?", id, true).Count(&passedAttempts)

	passRate := float64(0)
	if totalAttempts > 0 {
		passRate = (float64(passedAttempts) / float64(totalAttempts)) * 100
	}

	c.JSON(http.StatusOK, gin.H{
		"olympiad_id":     id,
		"total_attempts":  totalAttempts,
		"passed_attempts": passedAttempts,
		"pass_rate":       passRate,
	})
}
