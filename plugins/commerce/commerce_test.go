package commerce

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/admin"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/database/dbtest"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/plugin"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/plugingate"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/wallet"
)

type testFixture struct {
	db       *database.DB
	settings *settings.Service
	groups   *group.Store
	users    *user.Store
	wallet   *wallet.Store
	store    *Store
	host     *plugin.Host
	mux      *http.ServeMux
	allowed  *bool
}

func newTestFixture(t *testing.T) *testFixture {
	t.Helper()
	ctx := context.Background()
	db, err := database.Open(ctx, dbtest.Either(t, filepath.Join(t.TempDir(), "commerce.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	c := &Commerce{}
	if _, err := db.Migrate(ctx, c.Migrations()); err != nil {
		t.Fatal(err)
	}
	allowed := true
	gate := plugingate.Gate(func(string) bool { return allowed })
	set := settings.New(db)
	set.SetPluginGate(gate)
	if err := set.Load(ctx); err != nil {
		t.Fatal(err)
	}
	groups := group.NewStore(db)
	users := user.NewStore(db)
	wallets := wallet.NewStore(db)
	mux := http.NewServeMux()
	host := &plugin.Host{
		DB:       db,
		Settings: set,
		Users:    users,
		Groups:   groups,
		Wallet:   wallets,
		Mux:      mux,
		Gate:     gate,
	}
	if err := plugin.SetupAll(host); err != nil {
		t.Fatal(err)
	}
	store := NewStore(db, wallets, users, groups, set, nil)
	return &testFixture{
		db: db, settings: set, groups: groups, users: users, wallet: wallets,
		store: store, host: host, mux: mux, allowed: &allowed,
	}
}

func (f *testFixture) makeUser(t *testing.T, name, groupID string) user.User {
	t.Helper()
	u, err := f.users.Create(context.Background(), nil, user.CreateInput{
		Username: name, PasswordHash: "x", Role: user.RoleUser, Status: user.StatusActive, GroupID: groupID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestMigrationsPortableAndPurgeable(t *testing.T) {
	c := &Commerce{}
	for label, fsys := range map[string]fs.FS{"migrations": c.Migrations(), "purge": c.Purge()} {
		entries, err := fs.ReadDir(fsys, ".")
		if err != nil || len(entries) == 0 {
			t.Fatalf("%s empty or unreadable: %v", label, err)
		}
		for _, entry := range entries {
			raw, err := fs.ReadFile(fsys, entry.Name())
			if err != nil {
				t.Fatal(err)
			}
			if problems := database.PortabilityProblems(string(raw)); len(problems) > 0 {
				t.Errorf("%s/%s portability issues: %v", label, entry.Name(), problems)
			}
		}
	}

	// Verify purge drops all tables cleanly and reinstall migrates back cleanly.
	f := newTestFixture(t)
	ctx := context.Background()
	if err := f.db.Tx(ctx, func(tx *database.Tx) error {
		if err := database.RunScripts(ctx, tx, c.Purge()); err != nil {
			return err
		}
		versions, err := database.Versions(c.Migrations())
		if err != nil {
			return err
		}
		return database.Unrecord(ctx, tx, versions)
	}); err != nil {
		t.Fatalf("purge failed: %v", err)
	}
	if _, err := f.db.Migrate(ctx, c.Migrations()); err != nil {
		t.Fatalf("reinstall migrate failed: %v", err)
	}
}

func TestOrderFulfillmentIdempotencyGroupExpiryCommissionAndRefund(t *testing.T) {
	f := newTestFixture(t)
	ctx := context.Background()

	defGroup, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "Basic", IsDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	proGroup, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "Pro"})
	if err != nil {
		t.Fatal(err)
	}
	inviter := f.makeUser(t, "inviter", defGroup.ID)
	buyer := f.makeUser(t, "buyer", defGroup.ID)

	// Record invite relationship for affiliate commission (10%).
	codeID := id.New()
	if _, err := f.db.Exec(ctx,
		`INSERT INTO invite_codes (id, code, owner_id, max_uses, uses, created_at) VALUES (?, 'INV1', ?, 10, 1, ?)`,
		codeID, inviter.ID, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(ctx,
		`INSERT INTO invite_uses (user_id, code_id, inviter_id, created_at) VALUES (?, ?, ?, ?)`,
		buyer.ID, codeID, inviter.ID, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := f.settings.SetMany(ctx, map[string]string{SettingAffiliateRatePct: "10"}); err != nil {
		t.Fatal(err)
	}

	plan, err := f.store.CreatePlan(ctx, PlanInput{
		Name:         "Pro Bundle",
		Kind:         PlanBundle,
		PriceCents:   2000,
		WalletMicros: 20 * model.MicrosPerUnit,
		GroupID:      proGroup.ID,
		GroupDays:    30,
		Enabled:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	order, err := f.store.CreateOrder(ctx, OrderInput{
		UserID:       buyer.ID,
		PlanID:       plan.ID,
		PlanName:     plan.Name,
		Gateway:      GatewayStripe,
		AmountCents:  plan.PriceCents,
		Currency:     "USD",
		WalletMicros: plan.WalletMicros,
		GroupID:      plan.GroupID,
		GroupDays:    plan.GroupDays,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fulfill once.
	paid, dup, err := f.store.FulfillOrder(ctx, order.ID, "cs_test_1", "stripe")
	if err != nil || dup || paid.Status != OrderPaid {
		t.Fatalf("first fulfill: order=%+v dup=%v err=%v", paid, dup, err)
	}
	// Fulfill second time -> idempotent!
	_, dup2, err := f.store.FulfillOrder(ctx, order.ID, "cs_test_1", "stripe")
	if err != nil || !dup2 {
		t.Fatalf("second fulfill: dup=%v err=%v", dup2, err)
	}

	// Buyer got exactly 20 units and moved to Pro group with ~30d expiry.
	buyerWallet, err := f.wallet.Balance(ctx, nil, buyer.ID)
	if err != nil || buyerWallet.BalanceMicros != 20*model.MicrosPerUnit {
		t.Fatalf("buyer wallet = %+v, err=%v", buyerWallet, err)
	}
	reloadedBuyer, err := f.users.ByID(ctx, nil, buyer.ID)
	if err != nil || reloadedBuyer.GroupID != proGroup.ID || reloadedBuyer.GroupExpiresAt <= 0 {
		t.Fatalf("buyer group after fulfill = %+v, err=%v", reloadedBuyer, err)
	}

	// Inviter got exactly 10% = 2 units commission.
	inviterWallet, err := f.wallet.Balance(ctx, nil, inviter.ID)
	if err != nil || inviterWallet.BalanceMicros != 2*model.MicrosPerUnit {
		t.Fatalf("inviter wallet = %+v, want 2 units", inviterWallet)
	}

	// Refund order debits buyer back to 0 and claws back the inviter's affiliate commission.
	refunded, err := f.store.RefundOrder(ctx, order.ID, "admin1", "requested")
	if err != nil || refunded.Status != OrderRefunded {
		t.Fatalf("refund = %+v, err=%v", refunded, err)
	}
	buyerAfterRefund, _ := f.wallet.Balance(ctx, nil, buyer.ID)
	if buyerAfterRefund.BalanceMicros != 0 {
		t.Fatalf("buyer wallet after refund = %d, want 0", buyerAfterRefund.BalanceMicros)
	}
	buyerGroupAfterRefund, err := f.users.ByID(ctx, nil, buyer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if buyerGroupAfterRefund.GroupID != defGroup.ID || buyerGroupAfterRefund.GroupExpiresAt != 0 {
		t.Fatalf("buyer group after refund = (%s, %d), want default group (%s, 0)",
			buyerGroupAfterRefund.GroupID, buyerGroupAfterRefund.GroupExpiresAt, defGroup.ID)
	}
	inviterAfterRefund, _ := f.wallet.Balance(ctx, nil, inviter.ID)
	if inviterAfterRefund.BalanceMicros != 0 {
		t.Fatalf("inviter wallet after refund = %d, want 0 (commission clawback)", inviterAfterRefund.BalanceMicros)
	}
	var commCount int
	if err := f.db.QueryRow(ctx, `SELECT COUNT(*) FROM commerce_commissions WHERE order_id = ?`, order.ID).Scan(&commCount); err != nil || commCount != 0 {
		t.Fatalf("commerce_commissions rows after refund = %d (err=%v), want 0", commCount, err)
	}
}

func TestRefundStackedSubscriptionDeductsDaysOnly(t *testing.T) {
	f := newTestFixture(t)
	ctx := context.Background()

	defGroup, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "Basic", IsDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	proGroup, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "Pro"})
	if err != nil {
		t.Fatal(err)
	}
	buyer := f.makeUser(t, "sub_buyer", defGroup.ID)

	plan, err := f.store.CreatePlan(ctx, PlanInput{
		Name: "Pro 30d", Kind: PlanSubscription, PriceCents: 1500, GroupID: proGroup.ID, GroupDays: 30, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ord1, err := f.store.CreateOrder(ctx, OrderInput{
		UserID: buyer.ID, PlanID: plan.ID, PlanName: plan.Name, Gateway: GatewayManual,
		AmountCents: plan.PriceCents, Currency: "USD", GroupID: plan.GroupID, GroupDays: plan.GroupDays,
	})
	if err != nil {
		t.Fatal(err)
	}
	ord2, err := f.store.CreateOrder(ctx, OrderInput{
		UserID: buyer.ID, PlanID: plan.ID, PlanName: plan.Name, Gateway: GatewayManual,
		AmountCents: plan.PriceCents, Currency: "USD", GroupID: plan.GroupID, GroupDays: plan.GroupDays,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.FulfillOrder(ctx, ord1.ID, "m1", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.FulfillOrder(ctx, ord2.ID, "m2", "admin"); err != nil {
		t.Fatal(err)
	}
	afterTwo, err := f.users.ByID(ctx, nil, buyer.ID)
	if err != nil {
		t.Fatal(err)
	}
	dayMs := int64(24 * time.Hour / time.Millisecond)
	if afterTwo.GroupID != proGroup.ID || afterTwo.GroupExpiresAt < time.Now().UnixMilli()+59*dayMs {
		t.Fatalf("after 2 stacked subs: group=%s exp=%d", afterTwo.GroupID, afterTwo.GroupExpiresAt)
	}

	// Refund one of the two stacked orders: should deduct 30 days and keep Pro for ~30 days.
	if _, err := f.store.RefundOrder(ctx, ord2.ID, "admin", "partial"); err != nil {
		t.Fatal(err)
	}
	afterOneRefund, err := f.users.ByID(ctx, nil, buyer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterOneRefund.GroupID != proGroup.ID || afterOneRefund.GroupExpiresAt != afterTwo.GroupExpiresAt-30*dayMs {
		t.Fatalf("after refunding 1 of 2: group=%s exp=%d, want (%s, %d)",
			afterOneRefund.GroupID, afterOneRefund.GroupExpiresAt, proGroup.ID, afterTwo.GroupExpiresAt-30*dayMs)
	}

	// Refund the remaining order: should drop back to default group with group_expires_at = 0.
	if _, err := f.store.RefundOrder(ctx, ord1.ID, "admin", "full"); err != nil {
		t.Fatal(err)
	}
	afterAllRefunded, err := f.users.ByID(ctx, nil, buyer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterAllRefunded.GroupID != defGroup.ID || afterAllRefunded.GroupExpiresAt != 0 {
		t.Fatalf("after refunding all: group=%s exp=%d, want (%s, 0)",
			afterAllRefunded.GroupID, afterAllRefunded.GroupExpiresAt, defGroup.ID)
	}
}

func TestCommerceGatewayPermissionsAndCustomCheckoutCSP(t *testing.T) {
	f := newTestFixture(t)
	ctx := context.Background()

	settingsAdmin := user.User{ID: "u-settings", Role: user.RoleAdmin, AdminPermissions: []string{"settings"}}
	superAdmin := user.User{ID: "u-super", Role: user.RoleSuperAdmin}

	superOnlyKeys := []string{
		SettingStripeSecretKey,
		SettingStripeWebhookSecret,
		SettingStripeSuccessURL,
		SettingStripeCancelURL,
		SettingEpayAPIURL,
		SettingEpayPID,
		SettingEpayKey,
		SettingEpayNotifyURL,
		SettingEpayReturnURL,
		SettingCustomWebhookSecret,
		SettingCustomCheckoutURL,
	}
	for _, key := range superOnlyKeys {
		if admin.CanWriteSetting(f.settings, settingsAdmin, key) {
			t.Errorf("delegated settings admin was allowed to write %s", key)
		}
		if !admin.CanWriteSetting(f.settings, superAdmin, key) {
			t.Errorf("super admin was denied %s", key)
		}
	}
	// Non-sensitive display/compliance keys remain writable by settings admins.
	for _, key := range []string{SettingCurrencyCode, SettingICPNumber, SettingPSBNumber, SettingCompanyName, SettingSupportEmail} {
		if !admin.CanWriteSetting(f.settings, settingsAdmin, key) {
			t.Errorf("settings admin was denied %s", key)
		}
	}

	// Custom checkout URL widens frame-src, form-action, and payment policy when active.
	extBefore := f.host.PolicyExtensions()
	if len(extBefore.FrameOrigins) != 0 || len(extBefore.FormActions) != 0 || extBefore.AllowPayment {
		t.Fatalf("unexpected policy extensions before config: %+v", extBefore)
	}
	if err := f.settings.SetMany(ctx, map[string]string{
		SettingCustomCheckoutURL: "https://pay.custom.example/checkout/{order_id}",
	}); err != nil {
		t.Fatal(err)
	}
	extAfter := f.host.PolicyExtensions()
	if len(extAfter.FrameOrigins) != 1 || extAfter.FrameOrigins[0] != "https://pay.custom.example" {
		t.Fatalf("FrameOrigins = %v, want [https://pay.custom.example]", extAfter.FrameOrigins)
	}
	if len(extAfter.FormActions) != 1 || extAfter.FormActions[0] != "https://pay.custom.example" {
		t.Fatalf("FormActions = %v, want [https://pay.custom.example]", extAfter.FormActions)
	}
	if !extAfter.AllowPayment {
		t.Fatal("AllowPayment = false with SettingCustomCheckoutURL configured")
	}

	// Disabling the plugin closes all extensions immediately.
	*f.allowed = false
	extDisabled := f.host.PolicyExtensions()
	if len(extDisabled.FrameOrigins) != 0 || len(extDisabled.FormActions) != 0 || extDisabled.AllowPayment {
		t.Fatalf("policy extensions remained open while plugin disabled: %+v", extDisabled)
	}
}

func TestWebhookSignaturesAndReplayProtection(t *testing.T) {
	now := time.Now()
	payload := []byte(`{"type":"checkout.session.completed"}`)
	secret := "whsec_test_123"
	ts := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "." + string(payload)))
	sig := hex.EncodeToString(mac.Sum(nil))

	if err := VerifyStripeSignature(payload, "t="+ts+",v1="+sig, secret, now); err != nil {
		t.Fatalf("valid stripe signature rejected: %v", err)
	}
	if err := VerifyStripeSignature(payload, "t="+ts+",v1="+sig, secret, now.Add(10*time.Minute)); err == nil {
		t.Fatal("stale stripe timestamp was accepted")
	}
	if err := VerifyStripeSignature(payload, "t="+ts+",v1=deadbeef", secret, now); err == nil {
		t.Fatal("tampered stripe signature was accepted")
	}

	// EasyPay MD5 signing & verification.
	epayKey := "epay_secret_key"
	params := map[string]string{
		"pid":          "1001",
		"trade_no":     "T999",
		"out_trade_no": "ORD123",
		"type":         "alipay",
		"money":        "10.00",
		"trade_status": "TRADE_SUCCESS",
	}
	params["sign"] = SignEpay(params, epayKey)
	if err := VerifyEpaySignature(params, epayKey); err != nil {
		t.Fatalf("valid epay signature rejected: %v", err)
	}
	params["money"] = "999.00"
	if err := VerifyEpaySignature(params, epayKey); err == nil {
		t.Fatal("tampered epay amount was accepted")
	}

	// Custom HMAC webhook verification.
	customSecret := "custom_wh_secret"
	cmac := hmac.New(sha256.New, []byte(customSecret))
	cmac.Write(payload)
	csig := "sha256=" + hex.EncodeToString(cmac.Sum(nil))
	if err := VerifyCustomSignature(payload, csig, customSecret); err != nil {
		t.Fatalf("valid custom signature rejected: %v", err)
	}
	if err := VerifyCustomSignature(payload, "sha256=0000", customSecret); err == nil {
		t.Fatal("invalid custom signature accepted")
	}
}

func TestCouponRedemptionAndDisabledGateInertness(t *testing.T) {
	f := newTestFixture(t)
	ctx := context.Background()
	defGroup, _ := f.groups.Create(ctx, nil, group.CreateInput{Name: "Basic", IsDefault: true})
	alice := f.makeUser(t, "alice", defGroup.ID)
	bob := f.makeUser(t, "bob", defGroup.ID)

	if _, err := f.store.CreateCoupon(ctx, CouponInput{
		Code:         "WELCOME5",
		Kind:         CouponWalletCredit,
		WalletMicros: 5 * model.MicrosPerUnit,
		MaxUses:      1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.RedeemCoupon(ctx, alice.ID, "welcome5"); err != nil {
		t.Fatalf("alice redeem failed: %v", err)
	}
	if _, err := f.store.RedeemCoupon(ctx, alice.ID, "WELCOME5"); err == nil {
		t.Fatal("alice redeemed same coupon twice")
	}
	if _, err := f.store.RedeemCoupon(ctx, bob.ID, "WELCOME5"); err != ErrCouponExhausted {
		t.Fatalf("bob redeem got %v, want ErrCouponExhausted", err)
	}
	w, _ := f.wallet.Balance(ctx, nil, alice.ID)
	if w.BalanceMicros != 5*model.MicrosPerUnit {
		t.Fatalf("alice balance = %d, want 5 units", w.BalanceMicros)
	}

	// Custom webhook over HTTP succeeds when gate is open, 404 when gate is closed.
	_ = f.settings.SetMany(ctx, map[string]string{SettingCustomWebhookSecret: "sec123"})
	ord, err := f.store.CreateOrder(ctx, OrderInput{
		UserID: bob.ID, PlanName: "Topup", Gateway: GatewayCustom,
		AmountCents: 500, Currency: "USD", WalletMicros: 5 * model.MicrosPerUnit,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"order_id": ord.ID, "external_id": "ext1", "status": "paid"})
	mac := hmac.New(sha256.New, []byte("sec123"))
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))

	req := httptest.NewRequest(http.MethodPost, "/api/plugins/commerce/webhooks/custom", bytes.NewReader(body))
	req.Header.Set("X-Commerce-Signature", sig)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("webhook status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Disable gate -> public route returns 404.
	*f.allowed = false
	rec2 := httptest.NewRecorder()
	f.mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/plugins/commerce/info", nil))
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("disabled plugin route returned %d, want 404", rec2.Code)
	}
	_ = fmt.Sprint(rec2.Code)
}

func TestOrderGatewayValidationWebhookHardeningAndConcurrentFulfill(t *testing.T) {
	f := newTestFixture(t)
	ctx := context.Background()

	defGroup, _ := f.groups.Create(ctx, nil, group.CreateInput{Name: "Basic", IsDefault: true})
	buyer := f.makeUser(t, "buyer2", defGroup.ID)

	// Invalid group_id and out-of-range numeric bounds rejected on CreatePlan and CreateCoupon.
	if _, err := f.store.CreatePlan(ctx, PlanInput{
		Name: "Bad Group", Kind: PlanSubscription, PriceCents: 1000, GroupID: id.New(), GroupDays: 30, Enabled: true,
	}); err != ErrInvalidPlan {
		t.Fatalf("CreatePlan with unknown group_id got %v, want ErrInvalidPlan", err)
	}
	if _, err := f.store.CreatePlan(ctx, PlanInput{
		Name: "Overflow Days", Kind: PlanSubscription, PriceCents: 1000, GroupID: defGroup.ID, GroupDays: maxCommerceGroupDays + 1, Enabled: true,
	}); err != ErrInvalidPlan {
		t.Fatalf("CreatePlan with overflowing group_days got %v, want ErrInvalidPlan", err)
	}
	if _, err := f.store.CreatePlan(ctx, PlanInput{
		Name: "Overflow Wallet", Kind: PlanTopUp, PriceCents: 1000, WalletMicros: maxCommerceWalletMicros + 1, Enabled: true,
	}); err != ErrInvalidPlan {
		t.Fatalf("CreatePlan with overflowing wallet_micros got %v, want ErrInvalidPlan", err)
	}
	if _, err := f.store.CreateCoupon(ctx, CouponInput{
		Code: "BADGRP", Kind: CouponGroupDays, GroupID: id.New(), GroupDays: 7, MaxUses: 1,
	}); err != ErrInvalidCoupon {
		t.Fatalf("CreateCoupon with unknown group_id got %v, want ErrInvalidCoupon", err)
	}
	if _, err := f.store.CreateCoupon(ctx, CouponInput{
		Code: "BADDAYS", Kind: CouponGroupDays, GroupID: defGroup.ID, GroupDays: maxCommerceGroupDays + 1, MaxUses: 1,
	}); err != ErrInvalidCoupon {
		t.Fatalf("CreateCoupon with overflowing group_days got %v, want ErrInvalidCoupon", err)
	}

	plan, err := f.store.CreatePlan(ctx, PlanInput{
		Name: "Topup 10", Kind: PlanTopUp, PriceCents: 1000, WalletMicros: 10 * model.MicrosPerUnit, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Disabled gateway rejected on POST /api/plugins/commerce/orders.
	h := &handlers{host: f.host, store: f.store}
	createReq := httptest.NewRequest(http.MethodPost, "/api/plugins/commerce/orders",
		strings.NewReader(fmt.Sprintf(`{"plan_id":%q,"gateway":"stripe"}`, plan.ID)))
	createReq = createReq.WithContext(auth.WithUser(createReq.Context(), buyer))
	createRec := httptest.NewRecorder()
	if err := h.createOrder(createRec, createReq); err == nil {
		t.Fatal("createOrder accepted unconfigured stripe gateway")
	}

	// Stripe webhook hardening: reject gateway mismatch, $0 amount, and wrong currency.
	stripeSecret := "whsec_hardened"
	epayKey := "epay_hardened"
	customSecret := "custom_hardened"
	_ = f.settings.SetMany(ctx, map[string]string{
		SettingStripeWebhookSecret: stripeSecret,
		SettingEpayPID:             "2002",
		SettingEpayKey:             epayKey,
		SettingCustomWebhookSecret: customSecret,
	})

	stripeOrder, _ := f.store.CreateOrder(ctx, OrderInput{
		UserID: buyer.ID, PlanID: plan.ID, PlanName: plan.Name, Gateway: GatewayStripe,
		AmountCents: 1000, Currency: "USD", WalletMicros: 10 * model.MicrosPerUnit,
	})
	epayOrder, _ := f.store.CreateOrder(ctx, OrderInput{
		UserID: buyer.ID, PlanID: plan.ID, PlanName: plan.Name, Gateway: GatewayEpay,
		AmountCents: 1000, Currency: "CNY", WalletMicros: 10 * model.MicrosPerUnit,
	})
	customOrder, _ := f.store.CreateOrder(ctx, OrderInput{
		UserID: buyer.ID, PlanID: plan.ID, PlanName: plan.Name, Gateway: GatewayCustom,
		AmountCents: 1000, Currency: "USD", WalletMicros: 10 * model.MicrosPerUnit,
	})

	signStripe := func(payload []byte) string {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(stripeSecret))
		mac.Write([]byte(ts + "." + string(payload)))
		return "t=" + ts + ",v1=" + hex.EncodeToString(mac.Sum(nil))
	}
	postStripe := func(obj map[string]any) int {
		raw, _ := json.Marshal(map[string]any{"type": "checkout.session.completed", "data": map[string]any{"object": obj}})
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/commerce/webhooks/stripe", bytes.NewReader(raw))
		req.Header.Set("Stripe-Signature", signStripe(raw))
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := postStripe(map[string]any{"id": "cs_1", "client_reference_id": epayOrder.ID, "payment_status": "paid", "amount_total": 1000, "currency": "cny"}); code != http.StatusBadRequest {
		t.Fatalf("stripe webhook accepted epay order: status=%d", code)
	}
	if code := postStripe(map[string]any{"id": "cs_2", "client_reference_id": stripeOrder.ID, "payment_status": "paid", "amount_total": 0, "currency": "usd"}); code != http.StatusBadRequest {
		t.Fatalf("stripe webhook accepted $0 amount_total: status=%d", code)
	}
	if code := postStripe(map[string]any{"id": "cs_3", "client_reference_id": stripeOrder.ID, "payment_status": "paid", "amount_total": 1000, "currency": "jpy"}); code != http.StatusBadRequest {
		t.Fatalf("stripe webhook accepted mismatched currency: status=%d", code)
	}

	// EasyPay webhook hardening: reject wrong pid, missing money, Inf money, gateway mismatch.
	callEpay := func(params map[string]string) int {
		params["sign"] = SignEpay(params, epayKey)
		q := url.Values{}
		for k, v := range params {
			q.Set(k, v)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/plugins/commerce/webhooks/epay?"+q.Encode(), nil)
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := callEpay(map[string]string{"pid": "9999", "out_trade_no": epayOrder.ID, "trade_no": "T1", "trade_status": "TRADE_SUCCESS", "money": "10.00"}); code != http.StatusUnauthorized {
		t.Fatalf("epay webhook accepted wrong pid: status=%d", code)
	}
	if code := callEpay(map[string]string{"pid": "2002", "out_trade_no": epayOrder.ID, "trade_no": "T2", "trade_status": "TRADE_SUCCESS"}); code != http.StatusBadRequest {
		t.Fatalf("epay webhook accepted missing money: status=%d", code)
	}
	if code := callEpay(map[string]string{"pid": "2002", "out_trade_no": epayOrder.ID, "trade_no": "T3", "trade_status": "TRADE_SUCCESS", "money": "+Inf"}); code != http.StatusBadRequest {
		t.Fatalf("epay webhook accepted +Inf money: status=%d", code)
	}
	if code := callEpay(map[string]string{"pid": "2002", "out_trade_no": stripeOrder.ID, "trade_no": "T4", "trade_status": "TRADE_SUCCESS", "money": "10.00"}); code != http.StatusBadRequest {
		t.Fatalf("epay webhook accepted stripe order: status=%d", code)
	}

	// Custom webhook hardening: reject gateway mismatch and underpayment.
	postCustom := func(payload map[string]any) int {
		raw, _ := json.Marshal(payload)
		mac := hmac.New(sha256.New, []byte(customSecret))
		mac.Write(raw)
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/commerce/webhooks/custom", bytes.NewReader(raw))
		req.Header.Set("X-Commerce-Signature", hex.EncodeToString(mac.Sum(nil)))
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := postCustom(map[string]any{"order_id": stripeOrder.ID, "external_id": "c1", "status": "paid"}); code != http.StatusBadRequest {
		t.Fatalf("custom webhook accepted stripe order: status=%d", code)
	}
	if code := postCustom(map[string]any{"order_id": customOrder.ID, "external_id": "c2", "status": "paid", "amount_cents": 500}); code != http.StatusBadRequest {
		t.Fatalf("custom webhook accepted underpayment: status=%d", code)
	}

	// Concurrent FulfillOrder calls on the same order credit exactly once.
	var wg sync.WaitGroup
	start := make(chan struct{})
	const workers = 6
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, _, err := f.store.FulfillOrder(ctx, stripeOrder.ID, fmt.Sprintf("cs_race_%d", i), "stripe")
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent FulfillOrder error: %v", err)
		}
	}
	w, err := f.wallet.Balance(ctx, nil, buyer.ID)
	if err != nil || w.BalanceMicros != 10*model.MicrosPerUnit {
		t.Fatalf("buyer wallet after concurrent fulfill = %d (err=%v), want %d", w.BalanceMicros, err, 10*model.MicrosPerUnit)
	}
}
