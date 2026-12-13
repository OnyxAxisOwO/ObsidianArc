package commerce

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/admin"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/plugin"
)

type handlers struct {
	host  *plugin.Host
	store *Store
}

func (h *handlers) mount() {
	// Public / user routes (gated automatically by host.Handle).
	h.host.Handle("GET /api/plugins/commerce/info", httpx.Wrap(h.info))
	h.host.Handle("GET /api/plugins/commerce/catalog", auth.RequireUser(httpx.Wrap(h.catalog)))
	h.host.Handle("POST /api/plugins/commerce/orders", auth.RequireUser(httpx.Wrap(h.createOrder)))
	h.host.Handle("GET /api/plugins/commerce/orders", auth.RequireUser(httpx.Wrap(h.myOrders)))
	h.host.Handle("POST /api/plugins/commerce/coupons/redeem", auth.RequireUser(httpx.Wrap(h.redeemCoupon)))

	// Payment gateway webhooks (unauthenticated, signature-verified).
	h.host.Handle("POST /api/plugins/commerce/webhooks/stripe", httpx.Wrap(h.stripeWebhook))
	h.host.Handle("GET /api/plugins/commerce/webhooks/epay", httpx.Wrap(h.epayWebhook))
	h.host.Handle("POST /api/plugins/commerce/webhooks/epay", httpx.Wrap(h.epayWebhook))
	h.host.Handle("POST /api/plugins/commerce/webhooks/custom", httpx.Wrap(h.customWebhook))

	// Administrative routes (mounted behind admin.Handlers.Protect & plugin gate).
	if h.host.Admin != nil {
		h.host.Admin.Mount(admin.Route{Pattern: "GET /api/admin/commerce/plans", Permission: "usage", Plugin: Name, Handler: h.adminListPlans})
		h.host.Admin.Mount(admin.Route{Pattern: "POST /api/admin/commerce/plans", Permission: "usage", Plugin: Name, Handler: h.adminCreatePlan})
		h.host.Admin.Mount(admin.Route{Pattern: "PATCH /api/admin/commerce/plans/{id}", Permission: "usage", Plugin: Name, Handler: h.adminUpdatePlan})
		h.host.Admin.Mount(admin.Route{Pattern: "DELETE /api/admin/commerce/plans/{id}", Permission: "usage", Plugin: Name, Handler: h.adminDeletePlan})
		h.host.Admin.Mount(admin.Route{Pattern: "GET /api/admin/commerce/orders", Permission: "usage", Plugin: Name, Handler: h.adminListOrders})
		h.host.Admin.Mount(admin.Route{Pattern: "POST /api/admin/commerce/orders/{id}/approve", Permission: "usage", Plugin: Name, Handler: h.adminApproveOrder})
		h.host.Admin.Mount(admin.Route{Pattern: "POST /api/admin/commerce/orders/{id}/refund", Permission: "usage", Plugin: Name, Handler: h.adminRefundOrder})
		h.host.Admin.Mount(admin.Route{Pattern: "GET /api/admin/commerce/coupons", Permission: "usage", Plugin: Name, Handler: h.adminListCoupons})
		h.host.Admin.Mount(admin.Route{Pattern: "POST /api/admin/commerce/coupons", Permission: "usage", Plugin: Name, Handler: h.adminCreateCoupon})
		h.host.Admin.Mount(admin.Route{Pattern: "DELETE /api/admin/commerce/coupons/{id}", Permission: "usage", Plugin: Name, Handler: h.adminDeleteCoupon})
		h.host.Admin.Mount(admin.Route{Pattern: "GET /api/admin/commerce/stats", Permission: "usage", Plugin: Name, Handler: h.adminStats})
	}
}

func (h *handlers) enabledGateways() []string {
	var out []string
	if strings.TrimSpace(h.host.Settings.Get(SettingStripeSecretKey)) != "" {
		out = append(out, GatewayStripe)
	}
	if strings.TrimSpace(h.host.Settings.Get(SettingEpayAPIURL)) != "" &&
		strings.TrimSpace(h.host.Settings.Get(SettingEpayPID)) != "" &&
		strings.TrimSpace(h.host.Settings.Get(SettingEpayKey)) != "" {
		out = append(out, GatewayEpay)
	}
	if strings.TrimSpace(h.host.Settings.Get(SettingCustomCheckoutURL)) != "" ||
		strings.TrimSpace(h.host.Settings.Get(SettingCustomWebhookSecret)) != "" {
		out = append(out, GatewayCustom)
	}
	if strings.TrimSpace(h.host.Settings.Get(SettingManualInstructions)) != "" || len(out) == 0 {
		out = append(out, GatewayManual)
	}
	return out
}

func (h *handlers) publicInfo() map[string]any {
	currency := strings.TrimSpace(strings.ToUpper(h.host.Settings.Get(SettingCurrencyCode)))
	if currency == "" {
		currency = "USD"
	}
	symbol := h.host.Settings.Get(SettingCurrencySymbol)
	if symbol == "" {
		symbol = "$"
	}
	return map[string]any{
		"currency_code":       currency,
		"currency_symbol":     symbol,
		"gateways":            h.enabledGateways(),
		"manual_instructions": h.host.Settings.Get(SettingManualInstructions),
		"icp_number":          h.host.Settings.Get(SettingICPNumber),
		"psb_number":          h.host.Settings.Get(SettingPSBNumber),
		"company_name":        h.host.Settings.Get(SettingCompanyName),
		"support_email":       h.host.Settings.Get(SettingSupportEmail),
	}
}

func (h *handlers) info(w http.ResponseWriter, _ *http.Request) error {
	return httpx.WriteJSON(w, http.StatusOK, h.publicInfo())
}

func (h *handlers) catalog(w http.ResponseWriter, r *http.Request) error {
	plans, err := h.store.ListPlans(r.Context(), true)
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"plans": plans,
		"info":  h.publicInfo(),
	})
}

func (h *handlers) createOrder(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	var body struct {
		PlanID  string `json:"plan_id"`
		Gateway string `json:"gateway"`
		Note    string `json:"note"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 8*1024); err != nil {
		return err
	}
	if !id.Valid(body.PlanID) {
		return httpx.BadRequestCode("plan_required", "Select a valid plan.")
	}
	plan, err := h.store.PlanByID(r.Context(), body.PlanID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return httpx.NotFoundCode("plan_not_found", "No such plan.")
		}
		return httpx.Internal(err)
	}
	if !plan.Enabled {
		return httpx.BadRequestCode("plan_disabled", "That plan is not currently available.")
	}
	enabled := h.enabledGateways()
	gw := strings.TrimSpace(strings.ToLower(body.Gateway))
	if gw == "" {
		gw = enabled[0]
	} else {
		allowed := false
		for _, g := range enabled {
			if g == gw {
				allowed = true
				break
			}
		}
		if !allowed {
			return httpx.BadRequestCode("gateway_unavailable", "Selected payment method is not enabled.")
		}
	}
	currency := strings.TrimSpace(strings.ToUpper(h.host.Settings.Get(SettingCurrencyCode)))
	if currency == "" {
		currency = "USD"
	}

	order, err := h.store.CreateOrder(r.Context(), OrderInput{
		UserID:       account.ID,
		PlanID:       plan.ID,
		PlanName:     plan.Name,
		Gateway:      gw,
		AmountCents:  plan.PriceCents,
		Currency:     currency,
		WalletMicros: plan.WalletMicros,
		GroupID:      plan.GroupID,
		GroupDays:    plan.GroupDays,
		Note:         body.Note,
	})
	if err != nil {
		return httpx.BadRequestCode("invalid_order", "Could not create order.")
	}

	baseOrigin := ""
	if h.host.PublicURL != nil {
		baseOrigin = h.host.PublicURL()
	}

	switch gw {
	case GatewayStripe:
		sessID, checkoutURL, err := h.createStripeCheckout(r.Context(), order, baseOrigin)
		if err != nil {
			_ = h.store.CancelOrder(r.Context(), order.ID)
			return httpx.Unavailable("Payment provider could not start checkout.").WithCause(err)
		}
		_ = h.store.SetOrderCheckout(r.Context(), order.ID, sessID, checkoutURL)
		order.ExternalID = sessID
		order.CheckoutURL = checkoutURL
	case GatewayEpay:
		checkoutURL, err := h.buildEpayCheckoutURL(order, baseOrigin)
		if err != nil {
			_ = h.store.CancelOrder(r.Context(), order.ID)
			return httpx.BadRequestCode("gateway_unconfigured", "EasyPay gateway is not configured.")
		}
		_ = h.store.SetOrderCheckout(r.Context(), order.ID, "", checkoutURL)
		order.CheckoutURL = checkoutURL
	case GatewayCustom:
		checkoutURL := h.buildCustomCheckoutURL(order)
		if checkoutURL != "" {
			_ = h.store.SetOrderCheckout(r.Context(), order.ID, "", checkoutURL)
			order.CheckoutURL = checkoutURL
		}
	}

	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"order":               order,
		"manual_instructions": h.host.Settings.Get(SettingManualInstructions),
	})
}

func (h *handlers) myOrders(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	limit := parseInt(r.URL.Query().Get("limit"), 20)
	offset := parseInt(r.URL.Query().Get("offset"), 0)
	orders, total, err := h.store.ListOrders(r.Context(), account.ID, "", limit, offset)
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"orders": orders,
		"total":  total,
	})
}

func (h *handlers) redeemCoupon(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	var body struct {
		Code string `json:"code"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 4*1024); err != nil {
		return err
	}
	coupon, err := h.store.RedeemCoupon(r.Context(), account.ID, body.Code)
	if err != nil {
		switch {
		case errors.Is(err, ErrCouponDuplicate):
			return httpx.Conflict("coupon_already_used", "You have already redeemed this coupon.")
		case errors.Is(err, ErrCouponExhausted):
			return httpx.Conflict("coupon_exhausted", "This coupon has reached its redemption limit.")
		case errors.Is(err, ErrInvalidCoupon):
			return httpx.BadRequestCode("coupon_invalid", "Invalid or expired coupon code.")
		default:
			return httpx.Internal(err)
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"coupon": coupon})
}

// --- payment webhooks --------------------------------------------------------

func (h *handlers) stripeWebhook(w http.ResponseWriter, r *http.Request) error {
	payload, err := io.ReadAll(io.LimitReader(r.Body, 512*1024))
	if err != nil {
		return httpx.BadRequest("Could not read webhook body.")
	}
	secret := h.host.Settings.Get(SettingStripeWebhookSecret)
	if err := VerifyStripeSignature(payload, r.Header.Get("Stripe-Signature"), secret, time.Now()); err != nil {
		return httpx.Unauthorized("Invalid webhook signature.")
	}
	var event struct {
		Type string `json:"type"`
		Data struct {
			Object struct {
				ID                string            `json:"id"`
				ClientReferenceID string            `json:"client_reference_id"`
				PaymentStatus     string            `json:"payment_status"`
				AmountTotal       int64             `json:"amount_total"`
				Currency          string            `json:"currency"`
				Metadata          map[string]string `json:"metadata"`
			} `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		return httpx.BadRequest("Invalid webhook JSON.")
	}
	if event.Type != "checkout.session.completed" && event.Type != "checkout.session.async_payment_succeeded" {
		return httpx.WriteJSON(w, http.StatusOK, map[string]any{"ignored": true})
	}
	if event.Data.Object.PaymentStatus != "" && event.Data.Object.PaymentStatus != "paid" {
		return httpx.WriteJSON(w, http.StatusOK, map[string]any{"ignored": true})
	}
	orderID := event.Data.Object.ClientReferenceID
	if orderID == "" {
		orderID = event.Data.Object.Metadata["order_id"]
	}
	if !id.Valid(orderID) {
		return httpx.BadRequest("Missing order id.")
	}
	existing, err := h.store.OrderByID(r.Context(), orderID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return httpx.NotFound("Order not found.")
		}
		return httpx.Internal(err)
	}
	if existing.Gateway != GatewayStripe {
		return httpx.BadRequest("Order gateway mismatch.")
	}
	if existing.AmountCents > 0 && event.Data.Object.AmountTotal < existing.AmountCents {
		return httpx.BadRequest("Payment amount does not match order.")
	}
	if cur := strings.TrimSpace(event.Data.Object.Currency); cur != "" && !strings.EqualFold(cur, existing.Currency) {
		return httpx.BadRequest("Payment currency does not match order.")
	}
	order, dup, err := h.store.FulfillOrder(r.Context(), orderID, event.Data.Object.ID, "stripe")
	if err != nil {
		slog.ErrorContext(r.Context(), "stripe webhook fulfill failed", "order", orderID, "error", err)
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"order_id": order.ID, "duplicate": dup})
}

func (h *handlers) epayWebhook(w http.ResponseWriter, r *http.Request) error {
	params := map[string]string{}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		_ = r.ParseForm()
		for k, vals := range r.PostForm {
			if len(vals) > 0 {
				params[k] = vals[0]
			}
		}
	}
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 && params[k] == "" {
			params[k] = vals[0]
		}
	}
	if err := VerifyEpaySignature(params, h.host.Settings.Get(SettingEpayKey)); err != nil {
		return httpx.Unauthorized("Invalid signature.")
	}
	expectedPID := strings.TrimSpace(h.host.Settings.Get(SettingEpayPID))
	if expectedPID != "" && strings.TrimSpace(params["pid"]) != expectedPID {
		return httpx.Unauthorized("Merchant PID mismatch.")
	}
	if params["trade_status"] != "TRADE_SUCCESS" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("success"))
		return nil
	}
	orderID := strings.TrimSpace(params["out_trade_no"])
	if !id.Valid(orderID) {
		return httpx.BadRequest("Invalid out_trade_no.")
	}
	existing, err := h.store.OrderByID(r.Context(), orderID)
	if err != nil {
		return httpx.NotFound("Order not found.")
	}
	if existing.Gateway != GatewayEpay {
		return httpx.BadRequest("Order gateway mismatch.")
	}
	if existing.AmountCents > 0 {
		moneyStr := strings.TrimSpace(params["money"])
		paid, perr := strconv.ParseFloat(moneyStr, 64)
		if moneyStr == "" || perr != nil || math.IsNaN(paid) || math.IsInf(paid, 0) || int64(math.Round(paid*100)) < existing.AmountCents {
			return httpx.BadRequest("Amount mismatch.")
		}
	}
	if _, _, err := h.store.FulfillOrder(r.Context(), orderID, params["trade_no"], "epay"); err != nil {
		return httpx.Internal(err)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("success"))
	return nil
}

func (h *handlers) customWebhook(w http.ResponseWriter, r *http.Request) error {
	payload, err := io.ReadAll(io.LimitReader(r.Body, 256*1024))
	if err != nil {
		return httpx.BadRequest("Could not read webhook body.")
	}
	secret := h.host.Settings.Get(SettingCustomWebhookSecret)
	if err := VerifyCustomSignature(payload, r.Header.Get("X-Commerce-Signature"), secret); err != nil {
		return httpx.Unauthorized("Invalid signature.")
	}
	var body struct {
		OrderID     string `json:"order_id"`
		ExternalID  string `json:"external_id"`
		Status      string `json:"status"`
		AmountCents *int64 `json:"amount_cents"`
	}
	if err := json.Unmarshal(payload, &body); err != nil || !id.Valid(body.OrderID) {
		return httpx.BadRequest("Invalid payload.")
	}
	if body.Status != "" && body.Status != "paid" {
		return httpx.WriteJSON(w, http.StatusOK, map[string]any{"ignored": true})
	}
	existing, err := h.store.OrderByID(r.Context(), body.OrderID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return httpx.NotFound("Order not found.")
		}
		return httpx.Internal(err)
	}
	if existing.Gateway != GatewayCustom {
		return httpx.BadRequest("Order gateway mismatch.")
	}
	if body.AmountCents != nil && *body.AmountCents < existing.AmountCents {
		return httpx.BadRequest("Payment amount does not match order.")
	}
	order, dup, err := h.store.FulfillOrder(r.Context(), body.OrderID, body.ExternalID, "custom")
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return httpx.NotFound("Order not found.")
		}
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"order_id": order.ID, "duplicate": dup})
}

// --- admin endpoints ---------------------------------------------------------

func (h *handlers) adminListPlans(w http.ResponseWriter, r *http.Request) error {
	plans, err := h.store.ListPlans(r.Context(), false)
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"plans": plans, "total": len(plans)})
}

func (h *handlers) adminCreatePlan(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Name         string  `json:"name"`
		Description  string  `json:"description"`
		Kind         string  `json:"kind"`
		Price        float64 `json:"price"`
		PriceCents   *int64  `json:"price_cents"`
		WalletCredit float64 `json:"wallet_credit"`
		WalletMicros *int64  `json:"wallet_micros"`
		GroupID      string  `json:"group_id"`
		GroupDays    int     `json:"group_days"`
		Enabled      *bool   `json:"enabled"`
		SortOrder    int     `json:"sort_order"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 16*1024); err != nil {
		return err
	}
	if body.PriceCents == nil && (math.IsNaN(body.Price) || math.IsInf(body.Price, 0) || body.Price < 0 || body.Price > 1e12) {
		return httpx.BadRequestCode("invalid_plan", "Plan price must be a finite non-negative amount.")
	}
	if body.WalletMicros == nil && (math.IsNaN(body.WalletCredit) || math.IsInf(body.WalletCredit, 0) || body.WalletCredit < 0 || body.WalletCredit > 1e12) {
		return httpx.BadRequestCode("invalid_plan", "Plan wallet credit must be a finite non-negative amount.")
	}
	priceCents := int64(math.Round(body.Price * 100))
	if body.PriceCents != nil {
		priceCents = *body.PriceCents
	}
	walletMicros := model.UnitsToMicros(body.WalletCredit)
	if body.WalletMicros != nil {
		walletMicros = *body.WalletMicros
	}
	enabled := body.Enabled == nil || *body.Enabled
	plan, err := h.store.CreatePlan(r.Context(), PlanInput{
		Name:         body.Name,
		Description:  body.Description,
		Kind:         body.Kind,
		PriceCents:   priceCents,
		WalletMicros: walletMicros,
		GroupID:      body.GroupID,
		GroupDays:    body.GroupDays,
		Enabled:      enabled,
		SortOrder:    body.SortOrder,
	})
	if err != nil {
		if errors.Is(err, ErrInvalidPlan) {
			return httpx.BadRequestCode("invalid_plan", "Plan requires a name and either wallet credit or group days.")
		}
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{"plan": plan})
}

func (h *handlers) adminUpdatePlan(w http.ResponseWriter, r *http.Request) error {
	planID := r.PathValue("id")
	if !id.Valid(planID) {
		return httpx.BadRequest("Malformed plan id.")
	}
	var body struct {
		Name         *string  `json:"name"`
		Description  *string  `json:"description"`
		Kind         *string  `json:"kind"`
		Price        *float64 `json:"price"`
		PriceCents   *int64   `json:"price_cents"`
		WalletCredit *float64 `json:"wallet_credit"`
		WalletMicros *int64   `json:"wallet_micros"`
		GroupID      *string  `json:"group_id"`
		GroupDays    *int     `json:"group_days"`
		Enabled      *bool    `json:"enabled"`
		SortOrder    *int     `json:"sort_order"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 16*1024); err != nil {
		return err
	}
	upd := PlanUpdate{
		Name:        body.Name,
		Description: body.Description,
		Kind:        body.Kind,
		GroupID:     body.GroupID,
		GroupDays:   body.GroupDays,
		Enabled:     body.Enabled,
		SortOrder:   body.SortOrder,
	}
	if body.PriceCents != nil {
		upd.PriceCents = body.PriceCents
	} else if body.Price != nil {
		if math.IsNaN(*body.Price) || math.IsInf(*body.Price, 0) || *body.Price < 0 || *body.Price > 1e12 {
			return httpx.BadRequest("Invalid plan price.")
		}
		v := int64(math.Round(*body.Price * 100))
		upd.PriceCents = &v
	}
	if body.WalletMicros != nil {
		upd.WalletMicros = body.WalletMicros
	} else if body.WalletCredit != nil {
		if math.IsNaN(*body.WalletCredit) || math.IsInf(*body.WalletCredit, 0) || *body.WalletCredit < 0 || *body.WalletCredit > 1e12 {
			return httpx.BadRequest("Invalid plan wallet credit.")
		}
		v := model.UnitsToMicros(*body.WalletCredit)
		upd.WalletMicros = &v
	}
	plan, err := h.store.UpdatePlan(r.Context(), planID, upd)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return httpx.NotFound("No such plan.")
		}
		if errors.Is(err, ErrInvalidPlan) {
			return httpx.BadRequest("Invalid plan parameters.")
		}
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"plan": plan})
}

func (h *handlers) adminDeletePlan(w http.ResponseWriter, r *http.Request) error {
	planID := r.PathValue("id")
	if !id.Valid(planID) {
		return httpx.BadRequest("Malformed plan id.")
	}
	if err := h.store.DeletePlan(r.Context(), planID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return httpx.NotFound("No such plan.")
		}
		return httpx.Internal(err)
	}
	return httpx.NoContent(w)
}

func (h *handlers) adminListOrders(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	orders, total, err := h.store.ListOrders(r.Context(), q.Get("user_id"), q.Get("status"), parseInt(q.Get("limit"), 50), parseInt(q.Get("offset"), 0))
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"orders": orders, "total": total})
}

func (h *handlers) authoriseOrderTarget(r *http.Request, orderID string) error {
	actor := auth.MustUser(r.Context())
	if actor.IsSuperAdmin() || h.host.Users == nil {
		return nil
	}
	order, err := h.store.OrderByID(r.Context(), orderID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return httpx.NotFound("No such order.")
		}
		return httpx.Internal(err)
	}
	target, err := h.host.Users.ByID(r.Context(), nil, order.UserID)
	if err != nil {
		return nil
	}
	if target.IsAdmin() && !actor.CanManageAdmin(target) {
		return httpx.ForbiddenCode("admin_permission_denied", "You do not have permission to access this page or perform this action.")
	}
	return nil
}

func (h *handlers) adminApproveOrder(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())
	orderID := r.PathValue("id")
	if !id.Valid(orderID) {
		return httpx.BadRequest("Malformed order id.")
	}
	if err := h.authoriseOrderTarget(r, orderID); err != nil {
		return err
	}
	order, dup, err := h.store.FulfillOrder(r.Context(), orderID, "manual:"+actor.Username, actor.ID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return httpx.NotFound("No such order.")
		}
		if errors.Is(err, ErrOrderNotPending) {
			return httpx.Conflict("order_not_pending", "Only pending orders can be approved.")
		}
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"order": order, "duplicate": dup})
}

func (h *handlers) adminRefundOrder(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())
	orderID := r.PathValue("id")
	if !id.Valid(orderID) {
		return httpx.BadRequest("Malformed order id.")
	}
	if err := h.authoriseOrderTarget(r, orderID); err != nil {
		return err
	}
	var body struct {
		Note string `json:"note"`
	}
	_ = httpx.DecodeJSON(w, r, &body, 4*1024)
	order, err := h.store.RefundOrder(r.Context(), orderID, actor.ID, body.Note)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return httpx.NotFound("No such order.")
		}
		if errors.Is(err, ErrOrderNotPaid) {
			return httpx.Conflict("order_not_paid", "Only paid orders can be refunded.")
		}
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"order": order})
}

func (h *handlers) adminListCoupons(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	coupons, total, err := h.store.ListCoupons(r.Context(), parseInt(q.Get("limit"), 50), parseInt(q.Get("offset"), 0))
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"coupons": coupons, "total": total})
}

func (h *handlers) adminCreateCoupon(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Code         string  `json:"code"`
		Kind         string  `json:"kind"`
		WalletCredit float64 `json:"wallet_credit"`
		WalletMicros *int64  `json:"wallet_micros"`
		GroupID      string  `json:"group_id"`
		GroupDays    int     `json:"group_days"`
		MaxUses      int     `json:"max_uses"`
		ExpiresAt    int64   `json:"expires_at"`
		Note         string  `json:"note"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 8*1024); err != nil {
		return err
	}
	if body.WalletMicros == nil && (math.IsNaN(body.WalletCredit) || math.IsInf(body.WalletCredit, 0) || body.WalletCredit < 0 || body.WalletCredit > 1e12) {
		return httpx.BadRequest("Invalid coupon wallet credit.")
	}
	walletMicros := model.UnitsToMicros(body.WalletCredit)
	if body.WalletMicros != nil {
		walletMicros = *body.WalletMicros
	}
	coupon, err := h.store.CreateCoupon(r.Context(), CouponInput{
		Code:         body.Code,
		Kind:         body.Kind,
		WalletMicros: walletMicros,
		GroupID:      body.GroupID,
		GroupDays:    body.GroupDays,
		MaxUses:      body.MaxUses,
		ExpiresAt:    body.ExpiresAt,
		Note:         body.Note,
	})
	if err != nil {
		if errors.Is(err, ErrCouponCodeExists) {
			return httpx.Conflict("coupon_exists", "A coupon with that code already exists.")
		}
		if errors.Is(err, ErrInvalidCoupon) {
			return httpx.BadRequest("Invalid coupon fields.")
		}
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{"coupon": coupon})
}

func (h *handlers) adminDeleteCoupon(w http.ResponseWriter, r *http.Request) error {
	couponID := r.PathValue("id")
	if !id.Valid(couponID) {
		return httpx.BadRequest("Malformed coupon id.")
	}
	if err := h.store.DeleteCoupon(r.Context(), couponID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return httpx.NotFound("No such coupon.")
		}
		return httpx.Internal(err)
	}
	return httpx.NoContent(w)
}

func (h *handlers) adminStats(w http.ResponseWriter, r *http.Request) error {
	st, err := h.store.Stats(r.Context())
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"stats": st})
}

func parseInt(raw string, fallback int) int {
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return n
}
