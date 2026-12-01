package live

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accountui "github.com/ai-poet/cheaprouter-harness/internal/desktop/cheapauth"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
)

// Drive the real account window over a local gateway and pay service. The
// second order settles during cancellation: no cancellation POST is allowed.
func TestRechargeWindowOrderLifecycle(t *testing.T) {
	gateway := newCheapGateway(t)
	var creates, cancels, polls atomic.Int32
	var credited atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pay/api/orders/my":
			fmt.Fprint(w, `{"user":{"id":7,"balance":12.5},"summary":{"pending":0}}`)
		case "/pay/api/user":
			fmt.Fprint(w, `{"config":{"enabledPaymentTypes":["alipay","wxpay"],"minAmount":1,"maxAmount":1000,"maxPendingOrders":3,"methodLimits":{"alipay":{"available":false},"wxpay":{"available":true}}}}`)
		case "/pay/api/subscription-plans":
			fmt.Fprint(w, `{"plans":[{"id":"monthly","groupId":2,"name":"Monthly","price":25,"validityDays":1,"validityUnit":"month"}]}`)
		case "/api/v1/subscriptions/progress":
			if creates.Load() >= 3 {
				fmt.Fprint(w, `{"code":0,"data":[{"subscription":{"group_id":2,"status":"active","expires_at":"2027-01-01T00:00:00Z"}}]}`)
			} else {
				fmt.Fprint(w, `{"code":0,"data":[]}`)
			}
		case "/pay/api/orders":
			n := creates.Add(1)
			fmt.Fprintf(w, `{"orderId":"order-%d","statusAccessToken":"status-only","status":"PENDING","paymentType":"wxpay","qrCode":"weixin://fixture","amount":10}`, n)
		case "/pay/api/orders/order-1", "/pay/api/orders/order-2", "/pay/api/orders/order-3":
			if r.Header.Get("Authorization") != "" || r.URL.Query().Get("access_token") != "status-only" {
				t.Error("poll did not isolate order capability")
			}
			id := r.URL.Path[len("/pay/api/orders/"):]
			polls.Add(1)
			if id == "order-2" && credited.Load() || id == "order-3" {
				fmt.Fprintf(w, `{"id":%q,"status":"COMPLETED"}`, id)
			} else {
				fmt.Fprintf(w, `{"id":%q,"status":"PENDING"}`, id)
			}
		case "/pay/api/orders/order-1/cancel", "/pay/api/orders/order-2/cancel":
			cancels.Add(1)
			fmt.Fprint(w, `{}`)
		case "/api/v1/auth/me":
			if credited.Load() {
				fmt.Fprint(w, `{"code":0,"data":{"id":7,"username":"Dev","balance":22.5}}`)
				return
			}
			gateway.serve(w, r)
		default:
			gateway.serve(w, r)
		}
	}))
	t.Cleanup(server.Close)
	d := openCheapDesktop(t, func(d *cheapDesktop) { d.signedIn(server.URL, cheapTestAccess, time.Hour) })
	d.await("signed-in account", func() bool { return d.account().Stage == accountui.Ready })
	d.accountPage()
	tr := func(key string) string { return i18n.In("zh-CN", key) }
	buy := func() *accountui.RechargeDialog {
		d.click(tr("recharge_open"))
		d.await("payment form", func() bool { return d.account().Recharge != nil && d.account().Recharge.Config != nil })
		if got := d.account().Recharge.Method; got != "wxpay" {
			t.Fatalf("default method = %q, want wxpay (skipping unavailable alipay)", got)
		}
		d.click(i18n.In("zh-CN", "pay_plan_pay_cta", "amount", "$10.00"))
		d.await("order QR", func() bool { return d.account().Recharge.QR != nil })
		return d.account().Recharge
	}
	order := buy()
	if len(d.tester.OpenedURLs()) != 0 {
		t.Fatalf("weixin:// QR payload was opened as browser URL: %v", d.tester.OpenedURLs())
	}
	d.click(tr("pay_completed_check"))
	d.await("not-paid feedback after manual check", func() bool {
		return !order.CheckingStatus && order.Message == tr("pay_not_paid_yet")
	})
	d.await("automatic order poll", func() bool { return polls.Load() > 1 })
	order.CancelOrder()
	d.await("cancelled status", func() bool { return order.Terminal })
	if order.Status.Status != "CANCELLED" || cancels.Load() != 1 {
		t.Fatal("pending order did not cancel")
	}
	order.Close()
	d.tester.Frame()
	order = buy()
	credited.Store(true)
	order.CancelOrder()
	d.await("credited balance", func() bool { return d.account().Recharge == nil && d.account().Account.Balance == 22.5 })
	if cancels.Load() != 1 || creates.Load() != 2 {
		t.Fatal("settled order cancelled or purchase repeated")
	}
	d.account().OpenPlans()
	d.await("plan choices", func() bool { return d.account().Recharge.Listing && len(d.account().Recharge.Plans) == 1 })
	list := d.account().Recharge
	list.ChoosePlan(list.Plans[0])
	d.await("plan checkout", func() bool { return d.account().Recharge.Plan != nil && d.account().Recharge.Config != nil })
	d.click(i18n.In("zh-CN", "pay_plan_pay_cta", "amount", "\u00a525.00"))
	d.await("plan activated and subscription refreshed", func() bool {
		return d.account().Recharge.Activated && d.account().Recharge.OwnedGroups[2] && d.account().Recharge.Expiry != ""
	})
}

func TestRechargeBalanceRefreshBypassDebounceAndFocusReturn(t *testing.T) {
	prevPoll := hostedPayPollInterval
	hostedPayPollInterval = 15 * time.Millisecond
	t.Cleanup(func() { hostedPayPollInterval = prevPoll })

	gateway := newCheapGateway(t)
	var mu sync.Mutex
	balance := 12.5
	orderSettled := false
	redirectOrder := false
	var meCalls atomic.Int32
	var creates atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pay/api/orders/my":
			mu.Lock()
			b := balance
			mu.Unlock()
			fmt.Fprintf(w, `{"user":{"id":7,"balance":%.2f},"summary":{"pending":0}}`, b)
		case "/pay/api/user":
			fmt.Fprint(w, `{"config":{"enabledPaymentTypes":["wxpay"],"minAmount":1,"maxAmount":1000,"maxPendingOrders":3}}`)
		case "/pay/api/subscription-plans":
			fmt.Fprint(w, `{"plans":[]}`)
		case "/pay/api/orders":
			n := creates.Add(1)
			mu.Lock()
			isRedirect := redirectOrder
			mu.Unlock()
			if isRedirect {
				fmt.Fprintf(w, `{"orderId":"order-%d","statusAccessToken":"status-only","status":"PENDING","paymentType":"wxpay","payUrl":"https://pay.example.test/checkout/%d","amount":10}`, n, n)
			} else {
				fmt.Fprintf(w, `{"orderId":"order-%d","statusAccessToken":"status-only","status":"PENDING","paymentType":"wxpay","qrCode":"weixin://fixture","amount":10}`, n)
			}
		case "/pay/api/orders/order-1", "/pay/api/orders/order-2":
			id := r.URL.Path[len("/pay/api/orders/"):]
			mu.Lock()
			settled := orderSettled && id == "order-1"
			mu.Unlock()
			if settled {
				fmt.Fprintf(w, `{"id":%q,"status":"COMPLETED"}`, id)
			} else {
				fmt.Fprintf(w, `{"id":%q,"status":"PENDING"}`, id)
			}
		case "/api/v1/redeem":
			fmt.Fprint(w, `{"code":0,"data":{"value":5.0,"message":"Redeemed"}}`)
		case "/api/v1/auth/me":
			meCalls.Add(1)
			mu.Lock()
			b := balance
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"code":0,"data":{"id":7,"email":"dev@example.test","username":"Dev","plan":"Pro","balance":%.2f}}`, b)
		default:
			gateway.serve(w, r)
		}
	}))
	t.Cleanup(server.Close)

	d := openCheapDesktop(t, func(d *cheapDesktop) { d.signedIn(server.URL, cheapTestAccess, time.Hour) })
	d.await("signed-in ready", func() bool { return d.account().Stage == accountui.Ready && d.account().Account.Balance == 12.5 })

	// Freeze clock so every subsequent action happens within the 5-second debounce window.
	frozenNow := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d.runtime.cheapAuth.now = func() time.Time { return frozenNow }

	// Prime the debounce window via a normal account refresh.
	d.account().RefreshAccount()
	d.await("initial popover refresh settled", func() bool {
		return meCalls.Load() == 2 && !d.runtime.cheapAuth.accountRefreshing
	})

	// 1. Settled recharge order forces a balance refresh even inside the 5s debounce window.
	d.account().OpenRecharge()
	d.await("recharge form loaded", func() bool { return d.account().Recharge != nil && d.account().Recharge.Config != nil })
	d.account().Recharge.Submit(10, "wxpay")
	d.await("order-1 created", func() bool { return d.account().Recharge != nil && d.account().Recharge.OrderID == "order-1" })
	mu.Lock()
	balance = 22.5
	orderSettled = true
	mu.Unlock()
	d.account().Recharge.CheckStatus()
	d.await("order settlement bypassed debounce", func() bool {
		return d.account().Recharge == nil && d.account().Account.Balance == 22.5 && !d.runtime.cheapAuth.accountRefreshing
	})

	// 2. Redeem code forces a balance refresh even inside the 5s debounce window (and when new_balance is omitted).
	d.account().OpenRecharge()
	d.await("recharge form loaded for redeem", func() bool { return d.account().Recharge != nil && d.account().Recharge.Config != nil })
	mu.Lock()
	balance = 27.5
	mu.Unlock()
	d.account().Recharge.Redeem("GIFT-5")
	d.await("redeem forced account refresh", func() bool {
		return d.account().Account.Balance == 27.5 && !d.runtime.cheapAuth.accountRefreshing
	})

	// 3. External payment OpenURL redirect -> blur -> refocus triggers a forced refresh bypassing debounce.
	mu.Lock()
	redirectOrder = true
	mu.Unlock()
	d.account().Recharge.Submit(10, "wxpay")
	d.await("redirect order opened browser URL", func() bool {
		return d.account().Recharge != nil && d.account().Recharge.OrderID == "order-2" && len(d.tester.OpenedURLs()) == 1
	})
	mu.Lock()
	balance = 40.0
	mu.Unlock()
	d.tester.SetWindowActive(false)
	d.tester.Frame()
	d.tester.SetWindowActive(true)
	d.tester.Frame()
	d.await("focus return after OpenURL forced balance refresh", func() bool {
		return d.account().Account.Balance == 40.0 && !d.runtime.cheapAuth.accountRefreshing
	})

	// A subsequent blur/focus without another payment OpenURL does not call /auth/me again.
	callsAfterReturn := meCalls.Load()
	d.tester.SetWindowActive(false)
	d.tester.Frame()
	d.tester.SetWindowActive(true)
	for range 5 {
		d.tester.Frame()
	}
	if got := meCalls.Load(); got != callsAfterReturn {
		t.Fatalf("unrelated window refocus called /auth/me: got %d, want %d", got, callsAfterReturn)
	}

	// 4. watchHosted polling detects a balance change and triggers refreshAccount().
	d.account().Recharge.Close()
	d.tester.Frame()
	d.account().OpenRecharge()
	d.await("recharge form loaded for hosted center", func() bool { return d.account().Recharge != nil && d.account().Recharge.Config != nil })
	d.account().Recharge.OpenCenter()
	d.await("hosted center URL opened", func() bool { return len(d.tester.OpenedURLs()) == 2 })
	mu.Lock()
	balance = 55.0
	mu.Unlock()
	d.await("watchHosted updated balance and triggered refreshAccount", func() bool {
		return d.account().Account.Balance == 55.0 && meCalls.Load() >= callsAfterReturn+2 && !d.runtime.cheapAuth.accountRefreshing
	})
}
