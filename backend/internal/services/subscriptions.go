package services

import (
	"olympy-backend-go/internal/models"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GrantPremium gives a user premium for the given number of days, counted from the end of
// the time they already have. Call it only for a verified payment or an admin's decision.
func GrantPremium(tx *gorm.DB, userID uint, planID *uint, days int) (*models.UserSubscription, error) {
	if err := lockUser(tx, userID); err != nil {
		return nil, err
	}

	start := time.Now()
	var last models.UserSubscription
	err := tx.Where("user_id = ? AND is_active = ? AND end_date > ?", userID, true, start).
		Order("end_date DESC").Limit(1).Find(&last).Error
	if err != nil {
		return nil, err
	}
	if last.ID != 0 {
		start = last.EndDate
	}

	sub := models.UserSubscription{
		UserID:    userID,
		PlanID:    planID,
		StartDate: start,
		EndDate:   start.AddDate(0, 0, days),
		IsActive:  true,
	}
	if err := tx.Create(&sub).Error; err != nil {
		return nil, err
	}
	return &sub, setPremium(tx, userID, true)
}

// EndSubscription closes one subscription and takes premium away unless the user has
// another one.
func EndSubscription(tx *gorm.DB, id, userID uint) error {
	if err := lockUser(tx, userID); err != nil {
		return err
	}
	if err := tx.Model(&models.UserSubscription{}).Where("id = ?", id).Update("is_active", false).Error; err != nil {
		return err
	}
	var active int64
	err := tx.Model(&models.UserSubscription{}).
		Where("user_id = ? AND is_active = ? AND end_date > ?", userID, true, time.Now()).
		Count(&active).Error
	if err != nil || active > 0 {
		return err
	}
	return setPremium(tx, userID, false)
}

// RevokePremium closes every subscription of a user.
func RevokePremium(tx *gorm.DB, userID uint) error {
	if err := lockUser(tx, userID); err != nil {
		return err
	}
	err := tx.Model(&models.UserSubscription{}).
		Where("user_id = ? AND is_active = ?", userID, true).
		Update("is_active", false).Error
	if err != nil {
		return err
	}
	return setPremium(tx, userID, false)
}

// lockUser makes changes to one user's premium wait for each other. Otherwise an expiring
// subscription could switch off the premium that was paid for at the same moment.
func lockUser(tx *gorm.DB, userID uint) error {
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id = ?", userID).Find(&models.User{}).Error
}

func setPremium(tx *gorm.DB, userID uint, premium bool) error {
	return tx.Model(&models.User{}).Where("id = ?", userID).Update("is_premium", premium).Error
}
