package services

import (
	"olympy-backend-go/internal/database"
	"olympy-backend-go/internal/models"
	"path/filepath"
	"testing"
	"time"
)

func TestExpiredSubscriptionsEndPremium(t *testing.T) {
	if _, err := database.InitTestDB(filepath.Join(t.TempDir(), "test.db")); err != nil {
		t.Fatal(err)
	}
	yesterday, tomorrow := time.Now().AddDate(0, 0, -1), time.Now().AddDate(0, 0, 1)
	for _, tc := range []struct {
		name        string
		ends        []time.Time
		wantPremium bool
	}{
		{"only an expired subscription", []time.Time{yesterday}, false},
		{"an expired and a running one", []time.Time{yesterday, tomorrow}, true},
		{"premium without a subscription", nil, true},
	} {
		user := models.User{FullName: tc.name, Phone: tc.name[:19], NormalizedPhone: tc.name[:19], Password: "x", IsPremium: true}
		if err := database.DB.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
		for _, end := range tc.ends {
			sub := models.UserSubscription{UserID: user.ID, StartDate: end.AddDate(0, 0, -30), EndDate: end, IsActive: true}
			if err := database.DB.Create(&sub).Error; err != nil {
				t.Fatal(err)
			}
		}

		checkExpiredSubscriptions()

		database.DB.First(&user, user.ID)
		var active int64
		database.DB.Model(&models.UserSubscription{}).Where("user_id = ? AND is_active = ?", user.ID, true).Count(&active)
		wantActive := int64(0)
		if len(tc.ends) == 2 {
			wantActive = 1
		}
		if user.IsPremium != tc.wantPremium || active != wantActive {
			t.Errorf("%s: premium %v with %d active subscriptions, want %v with %d", tc.name, user.IsPremium, active, tc.wantPremium, wantActive)
		}
	}
}
