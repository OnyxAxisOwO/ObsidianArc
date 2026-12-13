package commerce

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
)

const stripeReplayTolerance = 5 * time.Minute

var errInvalidSignature = errors.New("commerce: invalid webhook signature")

// stripeClient is shared across checkout calls so connections pool cleanly
// without leaking transports, while blocking metadata destinations and
// cross-origin redirects that could leak the Stripe API key.
var stripeClient = &http.Client{
	Timeout: 15 * time.Second,
	Transport: &http.Transport{
		DialContext: (&net.Dialer{
			Timeout: 10 * time.Second,
			Control: adapter.RefuseDestination,
		}).DialContext,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  15 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	},
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// VerifyStripeSignature validates a Stripe-Signature header ("t=<unix>,v1=<hex>")
// against payload using secret and rejects timestamps outside +/- 5 minutes.
func VerifyStripeSignature(payload []byte, header, secret string, now time.Time) error {
	secret = strings.TrimSpace(secret)
	if secret == "" || strings.TrimSpace(header) == "" {
		return errInvalidSignature
	}
	var timestamp string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			timestamp = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	if timestamp == "" || len(sigs) == 0 {
		return errInvalidSignature
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errInvalidSignature
	}
	diff := now.Sub(time.Unix(ts, 0))
	if diff < -stripeReplayTolerance || diff > stripeReplayTolerance {
		return errInvalidSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(payload)
	expected := mac.Sum(nil)
	for _, s := range sigs {
		decoded, err := hex.DecodeString(s)
		if err != nil {
			continue
		}
		if hmac.Equal(decoded, expected) {
			return nil
		}
	}
	return errInvalidSignature
}

// SignEpay computes the standard EasyPay (易支付) MD5 signature over non-empty
// parameters sorted lexicographically, excluding "sign" and "sign_type".
func SignEpay(params map[string]string, key string) string {
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if k == "sign" || k == "sign_type" || strings.TrimSpace(v) == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(params[k])
	}
	b.WriteString(key)
	sum := md5.Sum([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// VerifyEpaySignature validates an EasyPay callback query/form map in constant time.
func VerifyEpaySignature(params map[string]string, key string) error {
	key = strings.TrimSpace(key)
	got := strings.ToLower(strings.TrimSpace(params["sign"]))
	if key == "" || got == "" {
		return errInvalidSignature
	}
	want := SignEpay(params, key)
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return errInvalidSignature
	}
	return nil
}

// VerifyCustomSignature validates an HMAC-SHA256 hex digest ("sha256=<hex>" or "<hex>").
func VerifyCustomSignature(payload []byte, header, secret string) error {
	secret = strings.TrimSpace(secret)
	sig := strings.TrimSpace(header)
	sig = strings.TrimPrefix(sig, "sha256=")
	if secret == "" || sig == "" {
		return errInvalidSignature
	}
	decoded, err := hex.DecodeString(sig)
	if err != nil {
		return errInvalidSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	if !hmac.Equal(decoded, mac.Sum(nil)) {
		return errInvalidSignature
	}
	return nil
}

func (h *handlers) createStripeCheckout(ctx context.Context, order Order, baseOrigin string) (sessionID, checkoutURL string, err error) {
	secretKey := strings.TrimSpace(h.host.Settings.Get(SettingStripeSecretKey))
	if secretKey == "" {
		return "", "", errors.New("stripe is not configured")
	}
	successURL := strings.TrimSpace(h.host.Settings.Get(SettingStripeSuccessURL))
	if successURL == "" && baseOrigin != "" {
		successURL = strings.TrimRight(baseOrigin, "/") + "/x/billing?paid=1"
	}
	cancelURL := strings.TrimSpace(h.host.Settings.Get(SettingStripeCancelURL))
	if cancelURL == "" && baseOrigin != "" {
		cancelURL = strings.TrimRight(baseOrigin, "/") + "/x/billing?cancelled=1"
	}
	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("client_reference_id", order.ID)
	form.Set("metadata[order_id]", order.ID)
	form.Set("metadata[user_id]", order.UserID)
	if successURL != "" {
		form.Set("success_url", successURL)
	}
	if cancelURL != "" {
		form.Set("cancel_url", cancelURL)
	}
	form.Set("line_items[0][price_data][currency]", strings.ToLower(order.Currency))
	form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(order.AmountCents, 10))
	name := order.PlanName
	if name == "" {
		name = "Account Top-Up"
	}
	form.Set("line_items[0][price_data][product_data][name]", name)
	form.Set("line_items[0][quantity]", "1")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.stripe.com/v1/checkout/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+secretKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := stripeClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("stripe returned HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.URL == "" {
		return "", "", errors.New("stripe response missing checkout url")
	}
	return parsed.ID, parsed.URL, nil
}

func (h *handlers) buildEpayCheckoutURL(order Order, baseOrigin string) (string, error) {
	apiURL := strings.TrimRight(strings.TrimSpace(h.host.Settings.Get(SettingEpayAPIURL)), "/")
	pid := strings.TrimSpace(h.host.Settings.Get(SettingEpayPID))
	key := strings.TrimSpace(h.host.Settings.Get(SettingEpayKey))
	if apiURL == "" || pid == "" || key == "" {
		return "", errors.New("easypay is not configured")
	}
	notifyURL := strings.TrimSpace(h.host.Settings.Get(SettingEpayNotifyURL))
	if notifyURL == "" && baseOrigin != "" {
		notifyURL = strings.TrimRight(baseOrigin, "/") + "/api/plugins/commerce/webhooks/epay"
	}
	returnURL := strings.TrimSpace(h.host.Settings.Get(SettingEpayReturnURL))
	if returnURL == "" && baseOrigin != "" {
		returnURL = strings.TrimRight(baseOrigin, "/") + "/x/billing?paid=1"
	}
	payType := strings.TrimSpace(h.host.Settings.Get(SettingEpayPayType))
	if payType == "" {
		payType = "alipay"
	}
	name := order.PlanName
	if name == "" {
		name = "Account Top-Up"
	}
	params := map[string]string{
		"pid":          pid,
		"type":         payType,
		"out_trade_no": order.ID,
		"notify_url":   notifyURL,
		"return_url":   returnURL,
		"name":         name,
		"money":        fmt.Sprintf("%.2f", float64(order.AmountCents)/100.0),
	}
	sign := SignEpay(params, key)
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	q.Set("sign", sign)
	q.Set("sign_type", "MD5")
	return apiURL + "/submit.php?" + q.Encode(), nil
}

func (h *handlers) buildCustomCheckoutURL(order Order) string {
	tmpl := strings.TrimSpace(h.host.Settings.Get(SettingCustomCheckoutURL))
	if tmpl == "" {
		return ""
	}
	replacer := strings.NewReplacer(
		"{order_id}", url.QueryEscape(order.ID),
		"{amount}", url.QueryEscape(fmt.Sprintf("%.2f", float64(order.AmountCents)/100.0)),
		"{currency}", url.QueryEscape(order.Currency),
	)
	return replacer.Replace(tmpl)
}
