package handlers

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"olympy-backend-go/internal/database"
	"olympy-backend-go/internal/models"
	"olympy-backend-go/internal/services"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// lockOrder finds a provider's order by its number. The row stays locked until the
// transaction ends, so a repeated request cannot be handled at the same time. The order is
// nil if there is no such order.
func lockOrder(tx *gorm.DB, provider string, number interface{}) (*models.PaymentTransaction, error) {
	id, ok := parseFlexUint(number)
	if !ok {
		return nil, nil
	}
	return lockFirstOrder(tx.Where("id = ? AND provider = ?", id, provider))
}

func lockFirstOrder(query *gorm.DB) (*models.PaymentTransaction, error) {
	var order models.PaymentTransaction
	err := query.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &order, err
}

// completeOrder records that the money for an order has arrived and opens its subscription.
func completeOrder(tx *gorm.DB, order *models.PaymentTransaction) error {
	var plan models.SubscriptionPlan
	if err := tx.Where("id = ?", order.PlanID).First(&plan).Error; err != nil {
		return err
	}
	sub, err := services.GrantPremium(tx, *order.UserID, order.PlanID, plan.DurationDays)
	if err != nil {
		return err
	}
	order.Status = "success"
	order.SubscriptionID = &sub.ID
	return tx.Save(order).Error
}

// ── Payme ───────────────────────────────────────────────────────────────────

const (
	paymePrefix = "payme_"
	// Payme gives up on a payment that is not finished 12 hours after it was created.
	paymeTimeout       = 12 * time.Hour
	paymeTimeoutReason = 4
)

type paymeRequest struct {
	Method string          `json:"method"`
	Params paymeParams     `json:"params"`
	ID     json.RawMessage `json:"id"`
}

type paymeParams struct {
	ID      string `json:"id"`
	Time    int64  `json:"time"`
	Amount  int64  `json:"amount"` // tiyin
	Account struct {
		OrderID interface{} `json:"order_id"`
	} `json:"account"`
	Reason *int  `json:"reason"`
	From   int64 `json:"from"`
	To     int64 `json:"to"`
}

// paymeError is a refusal that Payme understands. The buyer sees some of the messages.
type paymeError struct {
	Code    int       `json:"code"`
	Message paymeText `json:"message"`
	Data    string    `json:"data,omitempty"`
}

type paymeText struct {
	Uz string `json:"uz"`
	Ru string `json:"ru"`
	En string `json:"en"`
}

func (e *paymeError) Error() string { return e.Message.En }

var (
	errPaymeAccess        = &paymeError{Code: -32504, Message: paymeText{"Ruxsat yo'q", "Недостаточно привилегий", "Insufficient privilege"}}
	errPaymeParse         = &paymeError{Code: -32700, Message: paymeText{"So'rovni o'qib bo'lmadi", "Ошибка разбора запроса", "Parse error"}}
	errPaymeMethod        = &paymeError{Code: -32601, Message: paymeText{"Metod topilmadi", "Метод не найден", "Method not found"}}
	errPaymeSystem        = &paymeError{Code: -32400, Message: paymeText{"Tizim xatosi", "Системная ошибка", "System error"}}
	errPaymeAmount        = &paymeError{Code: -31001, Message: paymeText{"Summa noto'g'ri", "Неверная сумма", "Wrong amount"}}
	errPaymeNoTransaction = &paymeError{Code: -31003, Message: paymeText{"Tranzaksiya topilmadi", "Транзакция не найдена", "Transaction not found"}}
	errPaymeNotPossible   = &paymeError{Code: -31008, Message: paymeText{"Amalni bajarib bo'lmaydi", "Невозможно выполнить операцию", "The operation is not possible"}}
	errPaymeNoOrder       = &paymeError{Code: -31050, Message: paymeText{"Buyurtma topilmadi", "Заказ не найден", "Order not found"}, Data: "order_id"}
	errPaymeOrderClosed   = &paymeError{Code: -31051, Message: paymeText{"Buyurtma to'langan, bekor qilingan yoki to'lanmoqda", "Заказ оплачен, отменён или уже оплачивается", "The order is paid, cancelled or already being paid"}, Data: "order_id"}
)

var paymeMethods = map[string]func(*gorm.DB, paymeParams) (gin.H, error){
	"CheckPerformTransaction": paymeCheckPerform,
	"CreateTransaction":       paymeCreate,
	"PerformTransaction":      paymePerform,
	"CancelTransaction":       paymeCancel,
	"CheckTransaction":        paymeCheck,
	"GetStatement":            paymeStatement,
}

// verifyPaymeAuth accepts only requests with the merchant key. Without a key in the
// settings nothing is accepted, in development too.
func verifyPaymeAuth(c *gin.Context) bool {
	secretKey := paymentSetting("PAYME_SECRET_KEY")
	if secretKey == "" {
		return false
	}

	authHeader := c.GetHeader("Authorization")
	if !strings.HasPrefix(authHeader, "Basic ") {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(authHeader, "Basic "))
	if err != nil {
		return false
	}
	parts := strings.SplitN(string(decoded), ":", 2)
	if len(parts) != 2 || parts[0] != "Paycom" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(parts[1]), []byte(secretKey)) == 1
}

// PaymeWebhook handles Payme's Merchant API (JSON-RPC 2.0). Payme reserves an order with
// CreateTransaction and confirms the money with PerformTransaction.
func PaymeWebhook(c *gin.Context) {
	var rpc paymeRequest
	parseErr := c.ShouldBindJSON(&rpc)
	refuse := func(refusal *paymeError) {
		c.JSON(http.StatusOK, gin.H{"error": refusal, "id": rpc.ID})
	}
	if !verifyPaymeAuth(c) {
		refuse(errPaymeAccess)
		return
	}
	if parseErr != nil {
		refuse(errPaymeParse)
		return
	}
	method, ok := paymeMethods[rpc.Method]
	if !ok {
		refuse(errPaymeMethod)
		return
	}

	var result gin.H
	var refusal *paymeError
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		result, err = method(tx, rpc.Params)
		if errors.As(err, &refusal) {
			return nil // an answer, not a failure: a payment that timed out stays cancelled
		}
		return err
	})
	if err != nil {
		log.Printf("[Payme] %s failed: %v", rpc.Method, err)
		refusal = errPaymeSystem
	}
	if refusal != nil {
		refuse(refusal)
		return
	}
	c.JSON(http.StatusOK, gin.H{"result": result, "id": rpc.ID})
}

// checkPaymeOrder tells why a new payment cannot be started for an order, if it cannot.
func checkPaymeOrder(order *models.PaymentTransaction, amount int64) error {
	switch {
	case order == nil:
		return errPaymeNoOrder
	case order.Status != "pending" || order.ProviderTransactionID != nil:
		return errPaymeOrderClosed
	case amount != tiyin(order.Amount):
		return errPaymeAmount
	}
	return nil
}

func paymeCheckPerform(tx *gorm.DB, p paymeParams) (gin.H, error) {
	order, err := lockOrder(tx, "payme", p.Account.OrderID)
	if err != nil {
		return nil, err
	}
	return gin.H{"allow": true}, checkPaymeOrder(order, p.Amount)
}

func paymeCreate(tx *gorm.DB, p paymeParams) (gin.H, error) {
	order, err := lockOrder(tx, "payme", p.Account.OrderID)
	if err != nil {
		return nil, err
	}
	id := paymePrefix + p.ID
	repeated := order != nil && order.ProviderTransactionID != nil && *order.ProviderTransactionID == id
	if !repeated {
		if err := checkPaymeOrder(order, p.Amount); err != nil {
			return nil, err
		}
		order.ProviderTransactionID = &id
		order.PaymeTime = p.Time
		order.PaymeCreatedAt = time.Now().UnixMilli()
		if err := tx.Save(order).Error; err != nil {
			return nil, err
		}
	}
	if err := expirePayme(tx, order); err != nil {
		return nil, err
	}
	if order.Status != "pending" {
		return nil, errPaymeNotPossible
	}
	return gin.H{"create_time": order.PaymeCreatedAt, "transaction": fmt.Sprint(order.ID), "state": paymeState(order)}, nil
}

func paymePerform(tx *gorm.DB, p paymeParams) (gin.H, error) {
	order, err := lockPaymeTransaction(tx, p.ID)
	if err != nil {
		return nil, err
	}
	if err := expirePayme(tx, order); err != nil {
		return nil, err
	}
	if order.Status == "pending" {
		order.PaymePerformedAt = time.Now().UnixMilli()
		if err := completeOrder(tx, order); err != nil {
			return nil, err
		}
	}
	if order.Status != "success" {
		return nil, errPaymeNotPossible
	}
	return gin.H{"perform_time": order.PaymePerformedAt, "transaction": fmt.Sprint(order.ID), "state": paymeState(order)}, nil
}

func paymeCancel(tx *gorm.DB, p paymeParams) (gin.H, error) {
	order, err := lockPaymeTransaction(tx, p.ID)
	if err != nil {
		return nil, err
	}
	switch order.Status {
	case "pending":
		err = closePayme(tx, order, "cancelled", p.Reason)
	case "success":
		// The merchant returned the money, so the premium it paid for ends too.
		if err = services.EndSubscription(tx, *order.SubscriptionID, *order.UserID); err == nil {
			err = closePayme(tx, order, "refunded", p.Reason)
		}
	}
	return gin.H{"cancel_time": order.PaymeCancelledAt, "transaction": fmt.Sprint(order.ID), "state": paymeState(order)}, err
}

func paymeCheck(tx *gorm.DB, p paymeParams) (gin.H, error) {
	order, err := lockPaymeTransaction(tx, p.ID)
	if err != nil {
		return nil, err
	}
	return paymeDetails(order), nil
}

func paymeStatement(tx *gorm.DB, p paymeParams) (gin.H, error) {
	var orders []models.PaymentTransaction
	err := tx.Where("provider = ? AND provider_transaction_id IS NOT NULL AND payme_time BETWEEN ? AND ?", "payme", p.From, p.To).
		Order("payme_time, id").Find(&orders).Error
	if err != nil {
		return nil, err
	}
	list := make([]gin.H, 0, len(orders))
	for i := range orders {
		order := &orders[i]
		item := paymeDetails(order)
		item["id"] = strings.TrimPrefix(*order.ProviderTransactionID, paymePrefix)
		item["time"] = order.PaymeTime
		item["amount"] = tiyin(order.Amount)
		item["account"] = gin.H{"order_id": fmt.Sprint(order.ID)}
		list = append(list, item)
	}
	return gin.H{"transactions": list}, nil
}

func paymeDetails(order *models.PaymentTransaction) gin.H {
	return gin.H{
		"create_time":  order.PaymeCreatedAt,
		"perform_time": order.PaymePerformedAt,
		"cancel_time":  order.PaymeCancelledAt,
		"transaction":  fmt.Sprint(order.ID),
		"state":        paymeState(order),
		"reason":       order.PaymeCancelReason,
	}
}

// paymeState is the order's status in Payme's numbers.
func paymeState(order *models.PaymentTransaction) int {
	switch order.Status {
	case "success":
		return 2
	case "cancelled":
		return -1
	case "refunded":
		return -2
	default:
		return 1
	}
}

func lockPaymeTransaction(tx *gorm.DB, id string) (*models.PaymentTransaction, error) {
	order, err := lockFirstOrder(tx.Where("provider = ? AND provider_transaction_id = ?", "payme", paymePrefix+id))
	if err == nil && order == nil {
		return nil, errPaymeNoTransaction
	}
	return order, err
}

func expirePayme(tx *gorm.DB, order *models.PaymentTransaction) error {
	if order.Status != "pending" || time.Since(time.UnixMilli(order.PaymeTime)) < paymeTimeout {
		return nil
	}
	reason := paymeTimeoutReason
	return closePayme(tx, order, "cancelled", &reason)
}

func closePayme(tx *gorm.DB, order *models.PaymentTransaction, status string, reason *int) error {
	order.Status = status
	order.PaymeCancelledAt = time.Now().UnixMilli()
	order.PaymeCancelReason = reason
	return tx.Save(order).Error
}

// ── Click ───────────────────────────────────────────────────────────────────

// ClickRequest keeps every field as text, because the signature covers the values exactly
// as Click wrote them ("49000" and "49000.00" give different signatures).
type ClickRequest struct {
	ClickTransID      string `form:"click_trans_id" binding:"required"`
	ServiceID         string `form:"service_id" binding:"required"`
	MerchantTransID   string `form:"merchant_trans_id" binding:"required"` // our order number
	MerchantPrepareID string `form:"merchant_prepare_id"`
	Amount            string `form:"amount" binding:"required"`
	Action            string `form:"action" binding:"required"` // 0: Prepare, 1: Complete
	Error             string `form:"error" binding:"required"`
	ErrorNote         string `form:"error_note"`
	SignTime          string `form:"sign_time" binding:"required"`
	SignString        string `form:"sign_string" binding:"required"`
}

type clickStatus struct {
	Code int
	Note string
}

var (
	clickSuccess      = clickStatus{0, "Success"}
	clickBadSign      = clickStatus{-1, "SIGN CHECK FAILED!"}
	clickBadAmount    = clickStatus{-2, "Incorrect parameter amount"}
	clickNoAction     = clickStatus{-3, "Action not found"}
	clickAlreadyPaid  = clickStatus{-4, "Already paid"}
	clickNoOrder      = clickStatus{-5, "Order does not exist"}
	clickNoPrepare    = clickStatus{-6, "Transaction does not exist"}
	clickUpdateFailed = clickStatus{-7, "Failed to update the order"}
	clickBadRequest   = clickStatus{-8, "Error in request from click"}
	clickCancelled    = clickStatus{-9, "Transaction cancelled"}
)

// verifyClickSignature checks that Click sent the request. Without a key in the settings
// nothing is accepted, in development too.
func verifyClickSignature(req ClickRequest) bool {
	secretKey := paymentSetting("CLICK_SECRET_KEY")
	if secretKey == "" {
		return false
	}

	raw := req.ClickTransID + req.ServiceID + secretKey + req.MerchantTransID
	if req.Action == "1" {
		raw += req.MerchantPrepareID
	}
	raw += req.Amount + req.Action + req.SignTime
	sum := md5.Sum([]byte(raw))
	expected := hex.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(expected), []byte(strings.ToLower(req.SignString))) == 1
}

// ClickWebhook handles Click's SHOP API: Prepare asks whether an order can be paid, and
// Complete says whether the money has arrived.
func ClickWebhook(c *gin.Context) {
	reply := func(status clickStatus, extra gin.H) {
		resp := gin.H{"error": status.Code, "error_note": status.Note}
		for key, value := range extra {
			resp[key] = value
		}
		c.JSON(http.StatusOK, resp)
	}

	var req ClickRequest
	if err := c.ShouldBindWith(&req, binding.Form); err != nil {
		reply(clickBadRequest, nil)
		return
	}
	if !verifyClickSignature(req) {
		reply(clickBadSign, nil)
		return
	}

	var status clickStatus
	err := database.DB.Transaction(func(tx *gorm.DB) (err error) {
		status, err = processClick(tx, req)
		return err
	})
	if err != nil {
		log.Printf("[Click] order %q failed: %v", req.MerchantTransID, err)
		status = clickUpdateFailed
	}

	clickTransID, _ := strconv.ParseInt(req.ClickTransID, 10, 64)
	resp := gin.H{"click_trans_id": clickTransID, "merchant_trans_id": req.MerchantTransID}
	if status == clickSuccess {
		// Our order number identifies the payment in both steps.
		orderID, _ := parseFlexUint(req.MerchantTransID)
		if req.Action == "0" {
			resp["merchant_prepare_id"] = orderID
		} else {
			resp["merchant_confirm_id"] = orderID
		}
	}
	reply(status, resp)
}

func processClick(tx *gorm.DB, req ClickRequest) (clickStatus, error) {
	if req.Action != "0" && req.Action != "1" {
		return clickNoAction, nil
	}
	clickError, err := strconv.Atoi(req.Error)
	if err != nil {
		return clickBadRequest, nil
	}
	order, err := lockOrder(tx, "click", req.MerchantTransID)
	if err != nil {
		return clickUpdateFailed, err
	}
	prepareID, _ := parseFlexUint(req.MerchantPrepareID)
	switch {
	case order == nil:
		return clickNoOrder, nil
	case req.Action == "1" && prepareID != order.ID:
		return clickNoPrepare, nil
	case order.Status == "success":
		return clickAlreadyPaid, nil
	case order.Status != "pending":
		return clickCancelled, nil
	}
	amount, err := strconv.ParseFloat(req.Amount, 64)
	if err != nil || math.IsNaN(amount) || math.Abs(amount-order.Amount) > 0.01 {
		return clickBadAmount, nil
	}
	if req.Action == "0" {
		return clickSuccess, nil
	}

	id := "click_" + req.ClickTransID
	order.ProviderTransactionID = &id
	if clickError < 0 {
		order.Status = "failed"
		order.FailureReason = fmt.Sprintf("Click %d: %s", clickError, req.ErrorNote)
		return clickCancelled, tx.Save(order).Error
	}
	return clickSuccess, completeOrder(tx, order)
}
