package handlers

import (
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"olympy-backend-go/internal/database"
	"olympy-backend-go/internal/models"
	"olympy-backend-go/internal/services"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// unlimitedPremiumDays is how long a premium without an end date lasts.
const unlimitedPremiumDays = 100 * 365

type CheckoutRequest struct {
	PlanID   uint   `json:"plan_id" binding:"required"`
	Provider string `json:"provider" binding:"required"` // click, payme
}

type PromoCodeRequest struct {
	Code string `json:"code" binding:"required"`
}

// AdminPremiumRequest is what the admin panel's premium form sends. Duration is in days:
// 0 means no end date and -1 takes premium away.
type AdminPremiumRequest struct {
	Duration *int   `json:"duration" binding:"required,min=-1,max=3650"`
	PlanType string `json:"plan_type"`
	PlanName string `json:"plan_name"`
}

func ListPlans(c *gin.Context) {
	var plans []models.SubscriptionPlan
	if err := database.DB.Where("is_active = ?", true).Order("id").Find(&plans).Error; err != nil {
		jsonError(c, http.StatusInternalServerError, "Tariflarni yuklashda xatolik")
		return
	}
	c.JSON(http.StatusOK, plans)
}

// CreateCheckout opens an unpaid order and returns the provider's payment page for it. It
// never gives premium: that happens in the webhooks, when the provider confirms the money.
func CreateCheckout(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		jsonError(c, http.StatusUnauthorized, "Foydalanuvchi aniqlanmadi")
		return
	}

	var req CheckoutRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonError(c, http.StatusBadRequest, "Tarif va to'lov usuli tanlanishi shart")
		return
	}

	var plan models.SubscriptionPlan
	if err := database.DB.Where("id = ? AND is_active = ?", req.PlanID, true).First(&plan).Error; err != nil {
		jsonError(c, http.StatusNotFound, "Obuna rejasi topilmadi")
		return
	}
	if plan.Price <= 0 {
		jsonError(c, http.StatusBadRequest, "Bu tarif bepul, unga to'lov kerak emas")
		return
	}
	// The page treats 5xx as an outage and opens the support chat, so a provider that is
	// not connected yet is a 4xx.
	if !paymentsConfigured(req.Provider) {
		jsonError(c, http.StatusBadRequest, "Bu to'lov usuli hozircha ulanmagan")
		return
	}

	order := models.PaymentTransaction{
		UserID:   &userID,
		PlanID:   &plan.ID,
		Amount:   plan.Price,
		Provider: req.Provider,
		Status:   "pending",
	}
	if err := database.DB.Create(&order).Error; err != nil {
		jsonError(c, http.StatusInternalServerError, "Buyurtmani yaratishda xatolik")
		return
	}
	c.JSON(http.StatusCreated, gin.H{"order_id": order.ID, "payment_url": paymentURL(order)})
}

// paymentsConfigured reports whether the provider can take a payment and confirm it to us.
func paymentsConfigured(provider string) bool {
	var keys []string
	switch provider {
	case "click":
		keys = []string{"CLICK_SERVICE_ID", "CLICK_MERCHANT_ID", "CLICK_SECRET_KEY"}
	case "payme":
		keys = []string{"PAYME_MERCHANT_ID", "PAYME_SECRET_KEY"}
	default:
		return false
	}
	for _, key := range keys {
		if paymentSetting(key) == "" {
			return false
		}
	}
	return true
}

func paymentSetting(key string) string {
	return strings.TrimSpace(os.Getenv(key))
}

// paymentURL builds the provider's payment page address for an order.
func paymentURL(order models.PaymentTransaction) string {
	if order.Provider == "payme" {
		params := fmt.Sprintf("m=%s;ac.order_id=%d;a=%d;l=uz", paymentSetting("PAYME_MERCHANT_ID"), order.ID, tiyin(order.Amount))
		return "https://checkout.paycom.uz/" + base64.StdEncoding.EncodeToString([]byte(params))
	}
	return "https://my.click.uz/services/pay?" + url.Values{
		"service_id":        {paymentSetting("CLICK_SERVICE_ID")},
		"merchant_id":       {paymentSetting("CLICK_MERCHANT_ID")},
		"amount":            {strconv.FormatFloat(order.Amount, 'f', 2, 64)},
		"transaction_param": {fmt.Sprint(order.ID)},
	}.Encode()
}

// tiyin converts soums to Payme's unit.
func tiyin(soums float64) int64 {
	return int64(math.Round(soums * 100))
}

// GetSubscriptionStatus is polled by the payment window until the provider confirms.
func GetSubscriptionStatus(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		jsonError(c, http.StatusUnauthorized, "Foydalanuvchi aniqlanmadi")
		return
	}
	var user models.User
	if err := database.DB.Select("id", "is_premium").First(&user, userID).Error; err != nil {
		jsonError(c, http.StatusNotFound, "Foydalanuvchi topilmadi")
		return
	}
	c.JSON(http.StatusOK, gin.H{"is_premium": user.IsPremium})
}

// ValidatePromoCode only tells what a code offers. It does not give premium or use the
// code up, because nothing has been paid yet.
func ValidatePromoCode(c *gin.Context) {
	var req PromoCodeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonError(c, http.StatusBadRequest, "Promokodni kiriting")
		return
	}

	var promo models.PromoCode
	if err := database.DB.Where("code = ? AND is_active = ?", req.Code, true).First(&promo).Error; err != nil {
		jsonError(c, http.StatusNotFound, "Promokod mavjud emas yoki muddati o'tgan")
		return
	}
	if promo.ExpiresAt != nil && promo.ExpiresAt.Before(time.Now()) {
		jsonError(c, http.StatusBadRequest, "Promokod muddati tugagan")
		return
	}
	if promo.UsedCount >= promo.MaxUses {
		jsonError(c, http.StatusBadRequest, "Promokod limiti tugagan")
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":          "Promokod amal qiladi",
		"discount_percent": promo.DiscountPercent,
		"free_trial_days":  promo.FreeTrialDays,
	})
}

// AdminSetPremium gives a user premium without a payment, or takes it away.
func AdminSetPremium(c *gin.Context) {
	var req AdminPremiumRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		jsonError(c, http.StatusBadRequest, "Muddat noto'g'ri")
		return
	}

	id, _ := parseFlexUint(c.Param("id"))
	var user models.User
	if err := database.DB.First(&user, "id = ?", id).Error; err != nil {
		jsonError(c, http.StatusNotFound, "Foydalanuvchi topilmadi")
		return
	}

	err := database.DB.Transaction(func(tx *gorm.DB) error {
		if *req.Duration < 0 {
			return services.RevokePremium(tx, user.ID)
		}
		days := *req.Duration
		if days == 0 {
			days = unlimitedPremiumDays
		}
		planID, err := findPlanID(tx, req.PlanType, req.PlanName)
		if err != nil {
			return err
		}
		_, err = services.GrantPremium(tx, user.ID, planID, days)
		return err
	})
	if err == nil {
		err = database.DB.First(&user, user.ID).Error
	}
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Premium holatini saqlashda xatolik")
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Premium holati yangilandi", "user": SerializeUser(user)})
}

// findPlanID finds the plan the admin chose. The form sends only the tier ("Pro"), while a
// plan's name can go on ("Pro (1 yil)"). Premium does not depend on having a plan.
func findPlanID(tx *gorm.DB, planType, tier string) (*uint, error) {
	var plan models.SubscriptionPlan
	err := tx.Where("plan_type = ? AND (name = ? OR name LIKE ?)", planType, tier, tier+" %").Order("id").First(&plan).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &plan.ID, err
}
