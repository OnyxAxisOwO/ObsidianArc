// Package commerce is a built-in commercialization plugin providing prepaid
// wallet top-ups, paid subscription plans, payment gateways (Stripe, EasyPay /
// 易支付, custom webhooks, manual transfer), coupons, affiliate commissions,
// and ICP/compliance disclosure metadata.
package commerce

import (
	"embed"
	"fmt"
	"io/fs"
	"net/url"
	"strconv"
	"strings"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/plugin"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
)

const Name = "commerce"

const (
	SettingCurrencyCode        = "commerce.currency_code"
	SettingCurrencySymbol      = "commerce.currency_symbol"
	SettingStripeSecretKey     = "commerce.stripe_secret_key"
	SettingStripeWebhookSecret = "commerce.stripe_webhook_secret"
	SettingStripeSuccessURL    = "commerce.stripe_success_url"
	SettingStripeCancelURL     = "commerce.stripe_cancel_url"
	SettingEpayAPIURL          = "commerce.epay_api_url"
	SettingEpayPID             = "commerce.epay_pid"
	SettingEpayKey             = "commerce.epay_key"
	SettingEpayNotifyURL       = "commerce.epay_notify_url"
	SettingEpayReturnURL       = "commerce.epay_return_url"
	SettingEpayPayType         = "commerce.epay_pay_type"
	SettingCustomWebhookSecret = "commerce.custom_webhook_secret"
	SettingCustomCheckoutURL   = "commerce.custom_checkout_url"
	SettingManualInstructions  = "commerce.manual_instructions"
	SettingAffiliateRatePct    = "commerce.affiliate_rate_pct"
	SettingICPNumber           = "commerce.icp_number"
	SettingPSBNumber           = "commerce.psb_number"
	SettingCompanyName         = "commerce.company_name"
	SettingSupportEmail        = "commerce.support_email"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

//go:embed purge/*.sql
var purgeFS embed.FS

func init() {
	defineSettings()
	plugin.Register(&Commerce{})
}

func defineSettings() {
	defs := []settings.Definition{
		{Key: SettingCurrencyCode, Default: "USD", Plugin: Name, Permission: "settings", Validate: validateCurrencyCode},
		{Key: SettingCurrencySymbol, Default: "$", Plugin: Name, Permission: "settings"},
		// Payment gateway credentials and endpoints are super_admin-only so a
		// delegated settings administrator cannot divert checkouts or forge webhooks.
		{Key: SettingStripeSecretKey, Default: "", Plugin: Name, Secret: true, Permission: "super_admin"},
		{Key: SettingStripeWebhookSecret, Default: "", Plugin: Name, Secret: true, Permission: "super_admin"},
		{Key: SettingStripeSuccessURL, Default: "", Plugin: Name, Permission: "super_admin", Validate: validateOptionalHTTPURL},
		{Key: SettingStripeCancelURL, Default: "", Plugin: Name, Permission: "super_admin", Validate: validateOptionalHTTPURL},
		{Key: SettingEpayAPIURL, Default: "", Plugin: Name, Permission: "super_admin", Validate: validateOptionalHTTPURL},
		{Key: SettingEpayPID, Default: "", Plugin: Name, Permission: "super_admin"},
		{Key: SettingEpayKey, Default: "", Plugin: Name, Secret: true, Permission: "super_admin"},
		{Key: SettingEpayNotifyURL, Default: "", Plugin: Name, Permission: "super_admin", Validate: validateOptionalHTTPURL},
		{Key: SettingEpayReturnURL, Default: "", Plugin: Name, Permission: "super_admin", Validate: validateOptionalHTTPURL},
		{Key: SettingEpayPayType, Default: "alipay", Plugin: Name, Permission: "settings"},
		{Key: SettingCustomWebhookSecret, Default: "", Plugin: Name, Secret: true, Permission: "super_admin"},
		{Key: SettingCustomCheckoutURL, Default: "", Plugin: Name, Permission: "super_admin", Validate: validateOptionalHTTPURL},
		{Key: SettingManualInstructions, Default: "", Plugin: Name, Permission: "settings"},
		{Key: SettingAffiliateRatePct, Default: "0", Plugin: Name, Permission: "settings", Validate: validatePercent},
		{Key: SettingICPNumber, Default: "", Plugin: Name, Permission: "settings"},
		{Key: SettingPSBNumber, Default: "", Plugin: Name, Permission: "settings"},
		{Key: SettingCompanyName, Default: "", Plugin: Name, Permission: "settings"},
		{Key: SettingSupportEmail, Default: "", Plugin: Name, Permission: "settings"},
	}
	for _, d := range defs {
		settings.Define(d)
	}
}

func validateCurrencyCode(v string) error {
	v = strings.TrimSpace(strings.ToUpper(v))
	if v == "" {
		return nil
	}
	if len(v) < 3 || len(v) > 6 {
		return fmt.Errorf("currency code must be 3-6 uppercase letters")
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 'A' || v[i] > 'Z' {
			return fmt.Errorf("currency code must contain letters A-Z only")
		}
	}
	return nil
}

func validateOptionalHTTPURL(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("must be a valid http(s) URL")
	}
	return nil
}

func validatePercent(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 || f > 100 {
		return fmt.Errorf("affiliate rate must be between 0 and 100")
	}
	return nil
}

type Commerce struct{}

func (c *Commerce) Name() string { return Name }

func (c *Commerce) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Version: "1.0.0",
		Title: plugin.Text{
			EN: "Commerce & Billing",
			ZH: "商业化与支付",
		},
		Description: plugin.Text{
			EN: "Prepaid top-up plans, subscription bundles, Stripe/EasyPay/custom payment webhooks, coupons, affiliate commissions, and ICP compliance notices.",
			ZH: "提供预付费充值套餐、订阅组升级、Stripe/易支付/自定义回调网关、优惠码、邀请返佣与备案合规信息。",
		},
		Author:  "Obsidian Arc",
		License: "MIT",
	}
}

func (c *Commerce) Migrations() fs.FS {
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

func (c *Commerce) Purge() fs.FS {
	sub, err := fs.Sub(purgeFS, "purge")
	if err != nil {
		panic(err)
	}
	return sub
}

func (c *Commerce) Setup(host *plugin.Host) error {
	store := NewStore(host.DB, host.Wallet, host.Users, host.Groups, host.Settings, host.Notify)
	h := &handlers{host: host, store: store}
	h.mount()

	// Widen CSP and Permissions-Policy only while this plugin is enabled and a
	// payment gateway is actually configured.
	host.AllowFrameOrigin(func() string {
		if strings.TrimSpace(host.Settings.Get(SettingStripeSecretKey)) != "" {
			return "https://checkout.stripe.com"
		}
		return ""
	})
	host.AllowFrameOrigin(func() string {
		return originOf(host.Settings.Get(SettingCustomCheckoutURL))
	})
	host.AllowFormAction(func() string {
		if strings.TrimSpace(host.Settings.Get(SettingStripeSecretKey)) != "" {
			return "https://checkout.stripe.com"
		}
		return ""
	})
	host.AllowFormAction(func() string {
		return originOf(host.Settings.Get(SettingEpayAPIURL))
	})
	host.AllowFormAction(func() string {
		return originOf(host.Settings.Get(SettingCustomCheckoutURL))
	})
	host.AllowPaymentPolicy(func() bool {
		return strings.TrimSpace(host.Settings.Get(SettingStripeSecretKey)) != "" ||
			strings.TrimSpace(host.Settings.Get(SettingEpayAPIURL)) != "" ||
			originOf(host.Settings.Get(SettingCustomCheckoutURL)) != ""
	})

	if host.AuthHandlers != nil {
		host.AuthHandlers.Extend(Name, func(_ bool) map[string]any {
			return h.publicInfo()
		})
	}
	return nil
}

func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
