package main

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"olympy-backend-go/internal/database"
	"olympy-backend-go/internal/models"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	paymeKey    = "test-payme-key"
	clickSecret = "test-click-secret"
	studentID   = 4 // the demo student has no premium
	plusPlan    = 2 // 49 000 soums for 30 days
)

func connectPayments(t *testing.T) {
	t.Helper()
	t.Setenv("PAYME_MERCHANT_ID", "payme-merchant")
	t.Setenv("PAYME_SECRET_KEY", paymeKey)
	t.Setenv("CLICK_MERCHANT_ID", "111")
	t.Setenv("CLICK_SERVICE_ID", "222")
	t.Setenv("CLICK_SECRET_KEY", clickSecret)
}

func checkout(t *testing.T, router *gin.Engine, provider, token string) (uint, string) {
	t.Helper()
	resp := performJSON(router, http.MethodPost, "/api/billing/checkout/", map[string]interface{}{
		"plan_id": plusPlan, "provider": provider,
	}, token)
	if resp.Code != http.StatusCreated {
		t.Fatalf("checkout: got %d: %s", resp.Code, resp.Body.String())
	}
	out := decode[struct {
		OrderID    uint   `json:"order_id"`
		PaymentURL string `json:"payment_url"`
	}](t, resp.Body.Bytes())
	return out.OrderID, out.PaymentURL
}

type paymeReply struct {
	Result map[string]interface{} `json:"result"`
	Error  struct {
		Code int    `json:"code"`
		Data string `json:"data"`
	} `json:"error"`
	ID json.Number `json:"id"`
}

func payme(t *testing.T, router *gin.Engine, key, method string, params map[string]interface{}) paymeReply {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{"id": 77, "method": method, "params": params})
	req := httptest.NewRequest(http.MethodPost, "/api/billing/payme/", strings.NewReader(string(body)))
	req.RemoteAddr = fmt.Sprintf("198.51.100.%d:1234", testClient)
	if key != "" {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("Paycom:"+key)))
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	reply := decode[paymeReply](t, w.Body.Bytes())
	if w.Code != http.StatusOK || reply.ID != "77" {
		t.Errorf("%s: got status %d and id %q", method, w.Code, reply.ID)
	}
	return reply
}

func paymeOrder(orderID uint, transaction string, tiyin int) map[string]interface{} {
	return map[string]interface{}{
		"id": transaction, "time": time.Now().UnixMilli(), "amount": tiyin,
		"account": map[string]interface{}{"order_id": fmt.Sprint(orderID)},
	}
}

// click sends a request the way Click does: a form signed over the values as written.
func click(t *testing.T, router *gin.Engine, secret string, fields map[string]string) map[string]interface{} {
	t.Helper()
	form := url.Values{
		"click_trans_id": {"9001"}, "service_id": {"222"}, "click_paydoc_id": {"5"}, "amount": {"49000"},
		"action": {"0"}, "error": {"0"}, "error_note": {"Success"}, "sign_time": {"2026-12-24 22:00:00"},
	}
	for key, value := range fields {
		form.Set(key, value)
	}
	raw := form.Get("click_trans_id") + form.Get("service_id") + secret + form.Get("merchant_trans_id")
	if form.Get("action") == "1" {
		raw += form.Get("merchant_prepare_id")
	}
	sum := md5.Sum([]byte(raw + form.Get("amount") + form.Get("action") + form.Get("sign_time")))
	form.Set("sign_string", hex.EncodeToString(sum[:]))

	req := httptest.NewRequest(http.MethodPost, "/api/billing/click/", strings.NewReader(form.Encode()))
	req.RemoteAddr = fmt.Sprintf("198.51.100.%d:1234", testClient)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return decode[map[string]interface{}](t, w.Body.Bytes())
}

// checkPremium compares the student's premium and the days left with what is expected.
func checkPremium(t *testing.T, router *gin.Engine, token, when string, wantDays int) {
	t.Helper()
	resp := performJSON(router, http.MethodGet, "/api/billing/subscription/status/", nil, token)
	got := decode[struct {
		IsPremium bool `json:"is_premium"`
	}](t, resp.Body.Bytes()).IsPremium
	if got != (wantDays > 0) {
		t.Errorf("%s: is_premium is %v", when, got)
	}

	var last models.UserSubscription
	database.DB.Where("user_id = ? AND is_active = ?", studentID, true).Order("end_date DESC").Limit(1).Find(&last)
	days := 0
	if last.ID != 0 {
		days = int(time.Until(last.EndDate).Hours()/24 + 0.5)
	}
	if days != wantDays {
		t.Errorf("%s: %d days of premium left, want %d", when, days, wantDays)
	}
}

func TestPremiumIsNotGivenWithoutPayment(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	trial := models.PromoCode{Code: "SINOV", FreeTrialDays: 30, MaxUses: 1, IsActive: true}
	if err := database.DB.Create(&trial).Error; err != nil {
		t.Fatal(err)
	}

	post := func(path string, body map[string]interface{}) int {
		return performJSON(router, http.MethodPost, path, body, student).Code
	}
	buy := func(plan int, provider string) int {
		return post("/api/billing/checkout/", map[string]interface{}{"plan_id": plan, "provider": provider})
	}
	if code := buy(plusPlan, "payme"); code != http.StatusBadRequest {
		t.Errorf("checkout with a provider that is not connected: got %d, want 400", code)
	}
	connectPayments(t)
	if code := buy(1, "payme"); code != http.StatusBadRequest {
		t.Errorf("checkout of the free plan: got %d, want 400", code)
	}
	if code := buy(plusPlan, "cash"); code != http.StatusBadRequest {
		t.Errorf("checkout with an unknown provider: got %d, want 400", code)
	}
	if n := countRows(t, &models.PaymentTransaction{}); n != 0 {
		t.Errorf("%d orders after refused checkouts, want 0", n)
	}
	for _, provider := range []string{"payme", "click"} {
		if code := buy(plusPlan, provider); code != http.StatusCreated {
			t.Errorf("%s checkout: got %d, want 201", provider, code)
		}
	}
	if code := post("/api/billing/subscribe/", map[string]interface{}{"plan_id": plusPlan}); code != http.StatusNotFound {
		t.Errorf("the old subscribe route: got %d, want 404", code)
	}
	for _, path := range []string{"/api/billing/promo/", "/api/billing/promocode/validate/"} {
		if code := post(path, map[string]interface{}{"code": "SINOV"}); code != http.StatusOK {
			t.Errorf("%s: got %d, want 200", path, code)
		}
	}

	checkPremium(t, router, student, "after checkouts and promo codes", 0)
	if n := countRows(t, &models.UserSubscription{}); n != 0 {
		t.Errorf("%d subscriptions, want 0", n)
	}
}

func TestPaymentRequestsMustBeSigned(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	connectPayments(t)
	paymeID, _ := checkout(t, router, "payme", student)
	clickID, _ := checkout(t, router, "click", student)

	attack := func(when, key, secret string) {
		t.Helper()
		for _, method := range []string{"CreateTransaction", "PerformTransaction"} {
			if got := payme(t, router, key, method, paymeOrder(paymeID, "forged", 4900000)); got.Error.Code != -32504 {
				t.Errorf("%s, Payme %s: got error %d, want -32504", when, method, got.Error.Code)
			}
		}
		for _, action := range []string{"0", "1"} {
			got := click(t, router, secret, map[string]string{
				"action": action, "merchant_trans_id": fmt.Sprint(clickID), "merchant_prepare_id": fmt.Sprint(clickID),
			})
			if got["error"] != float64(-1) {
				t.Errorf("%s, Click action %s: got %v, want error -1", when, action, got)
			}
		}
	}
	attack("wrong keys", "guess", "guess")
	attack("no Authorization header", "", "")
	// An empty key in the settings must not turn into "everything is allowed".
	t.Setenv("PAYME_SECRET_KEY", "")
	t.Setenv("CLICK_SECRET_KEY", "")
	attack("keys not set", "", "")

	checkPremium(t, router, student, "after forged payments", 0)
}

func TestPaymePayment(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	connectPayments(t)
	orderID, link := checkout(t, router, "payme", student)

	params, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(link, "https://checkout.paycom.uz/"))
	if want := fmt.Sprintf("m=payme-merchant;ac.order_id=%d;a=4900000;l=uz", orderID); err != nil || string(params) != want {
		t.Errorf("the payment page gets %q (%v), want %q", params, err, want)
	}

	refused := func(method string, params map[string]interface{}, want int) {
		t.Helper()
		if got := payme(t, router, paymeKey, method, params); got.Error.Code != want {
			t.Errorf("%s %v: got error %d, want %d", method, params, got.Error.Code, want)
		}
	}
	accepted := func(method string, params map[string]interface{}) map[string]interface{} {
		t.Helper()
		got := payme(t, router, paymeKey, method, params)
		if got.Error.Code != 0 {
			t.Fatalf("%s: got error %d", method, got.Error.Code)
		}
		return got.Result
	}
	byID := map[string]interface{}{"id": "tx-1"}

	clickID, _ := checkout(t, router, "click", student)
	refused("CheckPerformTransaction", paymeOrder(9999, "tx-1", 4900000), -31050)
	refused("CheckPerformTransaction", paymeOrder(clickID, "tx-1", 4900000), -31050)
	refused("CreateTransaction", paymeOrder(orderID, "tx-1", 100), -31001)
	refused("PerformTransaction", byID, -31003)
	refused("Unknown", byID, -32601)
	if got := accepted("CheckPerformTransaction", paymeOrder(orderID, "", 4900000)); got["allow"] != true {
		t.Errorf("CheckPerformTransaction: got %v", got)
	}

	created := accepted("CreateTransaction", paymeOrder(orderID, "tx-1", 4900000))
	if again := accepted("CreateTransaction", paymeOrder(orderID, "tx-1", 4900000)); created["state"] != float64(1) || fmt.Sprint(again) != fmt.Sprint(created) {
		t.Errorf("a repeated CreateTransaction: got %v, first was %v", again, created)
	}
	refused("CreateTransaction", paymeOrder(orderID, "tx-2", 4900000), -31051)
	checkPremium(t, router, student, "after CreateTransaction", 0)

	performed := accepted("PerformTransaction", byID)
	checkPremium(t, router, student, "after PerformTransaction", 30)
	if again := accepted("PerformTransaction", byID); performed["state"] != float64(2) || fmt.Sprint(again) != fmt.Sprint(performed) {
		t.Errorf("a repeated PerformTransaction: got %v, first was %v", again, performed)
	}
	checkPremium(t, router, student, "after a repeated PerformTransaction", 30)
	refused("CreateTransaction", paymeOrder(orderID, "tx-3", 4900000), -31051)

	status := accepted("CheckTransaction", byID)
	if status["create_time"] != created["create_time"] || status["perform_time"] != performed["perform_time"] || status["reason"] != nil {
		t.Errorf("CheckTransaction: got %v, want the times of %v and %v", status, created, performed)
	}
	now := time.Now().UnixMilli()
	statement := accepted("GetStatement", map[string]interface{}{"from": now - 60000, "to": now})["transactions"].([]interface{})
	if len(statement) != 1 || statement[0].(map[string]interface{})["id"] != "tx-1" || statement[0].(map[string]interface{})["amount"] != float64(4900000) {
		t.Errorf("GetStatement: got %v, want tx-1 only", statement)
	}
	if old := accepted("GetStatement", map[string]interface{}{"from": 1, "to": 2})["transactions"]; len(old.([]interface{})) != 0 {
		t.Errorf("GetStatement for an empty period: got %v", old)
	}

	// The merchant returns the money in Payme's cabinet.
	cancel := map[string]interface{}{"id": "tx-1", "reason": 5}
	cancelled := accepted("CancelTransaction", cancel)
	if again := accepted("CancelTransaction", cancel); cancelled["state"] != float64(-2) || fmt.Sprint(again) != fmt.Sprint(cancelled) {
		t.Errorf("a repeated CancelTransaction: got %v, first was %v", again, cancelled)
	}
	refused("PerformTransaction", byID, -31008)
	if got := accepted("CheckTransaction", byID); got["reason"] != float64(5) {
		t.Errorf("CheckTransaction after a refund: got %v, want reason 5", got)
	}
	checkPremium(t, router, student, "after the refund", 0)
}

func TestUnfinishedPaymePaymentGivesNothing(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	connectPayments(t)

	cancelledID, _ := checkout(t, router, "payme", student)
	payme(t, router, paymeKey, "CreateTransaction", paymeOrder(cancelledID, "cancelled", 4900000))
	if got := payme(t, router, paymeKey, "CancelTransaction", map[string]interface{}{"id": "cancelled", "reason": 3}); got.Result["state"] != float64(-1) {
		t.Errorf("CancelTransaction before the money arrives: got %v, want state -1", got.Result)
	}

	expiredID, _ := checkout(t, router, "payme", student)
	payme(t, router, paymeKey, "CreateTransaction", paymeOrder(expiredID, "expired", 4900000))
	old := time.Now().Add(-13 * time.Hour).UnixMilli()
	if err := database.DB.Model(&models.PaymentTransaction{}).Where("id = ?", expiredID).Update("payme_time", old).Error; err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"cancelled", "expired"} {
		if got := payme(t, router, paymeKey, "PerformTransaction", map[string]interface{}{"id": id}); got.Error.Code != -31008 {
			t.Errorf("PerformTransaction for a payment that is %s: got error %d, want -31008", id, got.Error.Code)
		}
	}
	got := payme(t, router, paymeKey, "CheckTransaction", map[string]interface{}{"id": "expired"}).Result
	if got["state"] != float64(-1) || got["reason"] != float64(4) {
		t.Errorf("an expired payment: got %v, want state -1 and reason 4", got)
	}
	checkPremium(t, router, student, "after unfinished payments", 0)
}

func TestClickPayment(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	connectPayments(t)
	orderID, link := checkout(t, router, "click", student)
	if want := fmt.Sprintf("https://my.click.uz/services/pay?amount=49000.00&merchant_id=111&service_id=222&transaction_param=%d", orderID); link != want {
		t.Errorf("the payment page is %s, want %s", link, want)
	}

	send := func(fields map[string]string) map[string]interface{} {
		t.Helper()
		return click(t, router, clickSecret, fields)
	}
	order := fmt.Sprint(orderID)
	refused := func(what string, fields map[string]string, want int) {
		t.Helper()
		if got := send(fields); got["error"] != float64(want) {
			t.Errorf("%s: got %v, want error %d", what, got, want)
		}
	}
	paymeID, _ := checkout(t, router, "payme", student)
	refused("an unknown order", map[string]string{"merchant_trans_id": "9999"}, -5)
	refused("a Payme order", map[string]string{"merchant_trans_id": fmt.Sprint(paymeID)}, -5)
	refused("a wrong amount", map[string]string{"merchant_trans_id": order, "amount": "1000"}, -2)
	refused("an amount that is not a number", map[string]string{"merchant_trans_id": order, "amount": "NaN"}, -2)
	refused("an unknown action", map[string]string{"merchant_trans_id": order, "action": "2"}, -3)
	refused("a wrong prepare id", map[string]string{"merchant_trans_id": order, "action": "1", "merchant_prepare_id": "9999"}, -6)
	refused("no order number", nil, -8)

	prepared := send(map[string]string{"merchant_trans_id": order})
	if prepared["error"] != float64(0) || prepared["merchant_prepare_id"] != float64(orderID) || prepared["click_trans_id"] != float64(9001) {
		t.Fatalf("Prepare: got %v", prepared)
	}
	checkPremium(t, router, student, "after Prepare", 0)

	// Click may write the amount with or without decimals, and signs what it wrote.
	complete := map[string]string{"merchant_trans_id": order, "action": "1", "merchant_prepare_id": order, "amount": "49000.00"}
	if got := send(complete); got["error"] != float64(0) || got["merchant_confirm_id"] != float64(orderID) {
		t.Fatalf("Complete: got %v", got)
	}
	checkPremium(t, router, student, "after Complete", 30)
	refused("a repeated Complete", complete, -4)
	refused("Prepare for a paid order", map[string]string{"merchant_trans_id": order}, -4)
	checkPremium(t, router, student, "after a repeated Complete", 30)

	// Click reports a payment that did not go through with a negative error.
	failedID, _ := checkout(t, router, "click", student)
	failed := map[string]string{
		"merchant_trans_id": fmt.Sprint(failedID), "action": "1", "merchant_prepare_id": fmt.Sprint(failedID),
		"click_trans_id": "9002", "error": "-5017", "error_note": "Insufficient funds",
	}
	refused("a failed payment", failed, -9)
	failed["error"] = "0"
	refused("Complete after a failure", failed, -9)
	checkPremium(t, router, student, "after a failed payment", 30)

	// A renewal is added to the days that are left.
	renewalID, _ := checkout(t, router, "click", student)
	renewal := map[string]string{
		"merchant_trans_id": fmt.Sprint(renewalID), "action": "1", "merchant_prepare_id": fmt.Sprint(renewalID), "click_trans_id": "9003",
	}
	if got := send(renewal); got["error"] != float64(0) {
		t.Fatalf("renewal: got %v", got)
	}
	checkPremium(t, router, student, "after a renewal", 60)
}

func TestAdminControlsPremium(t *testing.T) {
	router, _ := setupTestApp(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	admin, _, _ := loginTestUser(t, router, "+998901234567", "admin123")
	set := func(token, user string, body map[string]interface{}) *httptest.ResponseRecorder {
		return performJSON(router, http.MethodPost, "/api/admin/users/"+user+"/toggle-premium/", body, token)
	}
	month := map[string]interface{}{"duration": 30, "plan_type": "student", "plan_name": "Pro"}

	if resp := set(student, "4", month); resp.Code != http.StatusForbidden {
		t.Errorf("a student gives themselves premium: got %d, want 403", resp.Code)
	}
	for _, body := range []map[string]interface{}{{}, {"duration": -2}, {"duration": 100000}} {
		if resp := set(admin, "4", body); resp.Code != http.StatusBadRequest {
			t.Errorf("%v: got %d, want 400", body, resp.Code)
		}
	}
	if resp := set(admin, "9999", month); resp.Code != http.StatusNotFound {
		t.Errorf("unknown user: got %d, want 404", resp.Code)
	}
	checkPremium(t, router, student, "after refused changes", 0)

	resp := set(admin, "4", month)
	user := decode[struct {
		User struct {
			IsPremium bool   `json:"is_premium"`
			Plan      string `json:"current_plan_name"`
		}
	}](t, resp.Body.Bytes()).User
	if resp.Code != http.StatusOK || !user.IsPremium || user.Plan != "Pro (1 yil)" {
		t.Errorf("30 days of Pro: got %d %+v", resp.Code, user)
	}
	checkPremium(t, router, student, "after 30 days from the admin", 30)

	set(admin, "4", map[string]interface{}{"duration": 0, "plan_type": "organization", "plan_name": "Pro"})
	checkPremium(t, router, student, "after premium without an end", 30+100*365)

	if resp := set(admin, "4", map[string]interface{}{"duration": -1}); resp.Code != http.StatusOK {
		t.Errorf("taking premium away: got %d", resp.Code)
	}
	checkPremium(t, router, student, "after the admin took it away", 0)
}

func TestParallelPaymentsAreCountedOnce(t *testing.T) {
	router, _ := setupTestApp(t)
	requirePostgres(t)
	student, _, _ := loginTestUser(t, router, "+998909998877", "student123")
	connectPayments(t)

	// Payme repeats PerformTransaction for one payment while two others are confirmed.
	ids := []string{"tx-0", "tx-0", "tx-0", "tx-1", "tx-2"}
	for _, id := range ids[2:] {
		orderID, _ := checkout(t, router, "payme", student)
		payme(t, router, paymeKey, "CreateTransaction", paymeOrder(orderID, id, 4900000))
	}
	replies := make([]paymeReply, len(ids))
	whileLocked(t, len(ids), func(tx *gorm.DB) error {
		return tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&models.User{}, studentID).Error
	}, func(i int) {
		replies[i] = payme(t, router, paymeKey, "PerformTransaction", map[string]interface{}{"id": ids[i]})
	})
	for i, reply := range replies {
		if reply.Result["state"] != float64(2) {
			t.Errorf("PerformTransaction %s: got %+v", ids[i], reply)
		}
	}
	checkPremium(t, router, student, "after three payments", 90)
}
