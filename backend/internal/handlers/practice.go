package handlers

import (
	"net/http"
	"olympy-backend-go/internal/database"
	"olympy-backend-go/internal/models"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type PracticeSubmitRequest struct {
	QuestionID     uint   `json:"question_id" binding:"required"`
	SelectedAnswer string `json:"selected_answer" binding:"required"`
}

// practiceQuestions selects the questions a user may practise: those of finished olympiads
// in their own centers, and shared ones that belong to no center or olympiad. Practice
// shows the right answer, so a question that a coming or running exam may use is left out.
func practiceQuestions(userID uint) *gorm.DB {
	centerIDs := userManagedCenterIDs(userID, "owner", "manager", "teacher", "student")
	finished := database.DB.Model(&models.Olympiad{}).Select("id").Where("status = ?", "finished")
	return database.DB.Where(
		"(olympiad_id IN (?) AND (center_id IS NULL OR center_id IN ?)) OR (olympiad_id IS NULL AND center_id IS NULL)",
		finished, centerIDs,
	)
}

// listPracticeQuestions returns practice questions without their answers.
func listPracticeQuestions(query *gorm.DB) ([]gin.H, error) {
	var questions []models.Question
	if err := query.Order("id").Find(&questions).Error; err != nil {
		return nil, err
	}
	out := make([]gin.H, 0, len(questions))
	for _, q := range questions {
		out = append(out, SerializeQuestion(q, false))
	}
	return out, nil
}

func GetPracticeQuestions(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		jsonError(c, http.StatusUnauthorized, "Foydalanuvchi aniqlanmadi")
		return
	}

	query := practiceQuestions(userID).Limit(20)
	if subject := strings.TrimSpace(c.Query("subject")); subject != "" {
		query = query.Where("subject = ?", subject)
	}

	out, err := listPracticeQuestions(query)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Savollarni yuklashda xatolik")
		return
	}
	c.JSON(http.StatusOK, out)
}

func StartPractice(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		jsonError(c, http.StatusUnauthorized, "Foydalanuvchi aniqlanmadi")
		return
	}

	out, err := listPracticeQuestions(practiceQuestions(userID).Limit(10))
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Savollarni yuklashda xatolik")
		return
	}
	c.JSON(http.StatusOK, gin.H{"questions": out})
}

func SubmitPracticeAnswer(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		jsonError(c, http.StatusUnauthorized, "Foydalanuvchi aniqlanmadi")
		return
	}

	var req PracticeSubmitRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonError(c, http.StatusBadRequest, "Savol va javob tanlanishi shart")
		return
	}

	var q models.Question
	if err := practiceQuestions(userID).Where("id = ?", req.QuestionID).First(&q).Error; err != nil {
		jsonError(c, http.StatusNotFound, "Savol topilmadi")
		return
	}

	isCorrect := strings.TrimSpace(strings.ToLower(req.SelectedAnswer)) == strings.TrimSpace(strings.ToLower(q.CorrectAnswer))

	c.JSON(http.StatusOK, gin.H{
		"is_correct":     isCorrect,
		"correct_answer": q.CorrectAnswer,
		"explanation":    q.Explanation,
		"points":         q.Points,
	})
}
