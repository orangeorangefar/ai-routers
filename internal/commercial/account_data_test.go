// 职责: 测试用户数据导出（内容完整、含按次与估算扣费、退款、两步验证状态和每日上限，不含 Key 值、成本价和两步验证密钥）
//   与注销账号（密码确认、余额与套餐须确认放弃、钱包结清、Key 归档、匿名化、会话吊销、删除两步验证、邮箱可重新注册、审计）。
// 关联文件:
//   internal/commercial/account_data.go
//   internal/commercial/sessions.go
//   internal/server/biz/api_key.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/oidcidentity"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
)

type accountDataFixture struct {
	svc     *Service
	client  *ent.Client
	project *ent.Project
}

// newAccountDataFixture wires the API key service, which newAccountsService leaves out.
func newAccountDataFixture(t *testing.T) *accountDataFixture {
	t.Helper()
	svc, client := newAccountsService(t, DefaultConfig())
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory}, Ent: client, ProjectService: svc.projectService, KeyPrefix: "ah",
	})
	t.Cleanup(keys.Stop)
	svc.authService.APIKeyService = keys
	project := client.Project.Create().SetName("default").SaveX(authz.WithTestBypass(context.Background()))
	return &accountDataFixture{svc: svc, client: client, project: project}
}

func (f *accountDataFixture) user(t *testing.T, email string, owner bool) *ent.User {
	t.Helper()
	hashed, err := biz.HashPassword("password-1")
	require.NoError(t, err)
	return f.client.User.Create().SetEmail(email).SetPassword(hashed).SetFirstName("Ada").SetLastName("Lovelace").
		SetIsOwner(owner).SaveX(authz.WithTestBypass(context.Background()))
}

func (f *accountDataFixture) apiKey(t *testing.T, u *ent.User, typ apikey.Type) *ent.APIKey {
	t.Helper()
	key, err := biz.GenerateAPIKey("ah")
	require.NoError(t, err)
	return f.client.APIKey.Create().SetKey(key).SetName(string(typ) + " key").SetType(typ).SetUser(u).SetProject(f.project).
		SaveX(authz.WithTestBypass(context.Background()))
}

func TestExportAccountData(t *testing.T) {
	f := newAccountDataFixture(t)
	ctx := context.Background()
	u := f.user(t, "me@example.com", false)
	key := f.apiKey(t, u, apikey.TypeUser)
	f.client.OIDCIdentity.Create().SetIssuer("https://idp.example.com").SetSubject("sub-1").SetEmail("me@idp.example.com").
		SetIdpName("Example").SetUserID(u.ID).SaveX(authz.WithTestBypass(ctx))
	store := f.svc.store
	_, err := store.EnsureWallet(ctx, u.ID, 0, nil)
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, u.ID, 9_000_000, LedgerTypeTopup, "topup:1", "test top-up", true, false)
	require.NoError(t, err)
	_, err = store.CreateOrder(ctx, Order{
		OrderNo: "ORD-EXPORT-1", UserID: u.ID, OrderType: OrderTypeTopup, Provider: "sandbox",
		AmountMicro: 9_000_000, Currency: "USD", Status: OrderStatusPaid, ExpiresAt: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	plan, err := store.CreatePlan(ctx, Plan{
		Slug: "starter", NameZh: "入门", NameEn: "Starter", PriceMicro: 1_000_000,
		DurationDays: 30, MonthlyQuotaMicro: 1_000_000, AllowedModels: []string{}, Enabled: true,
	})
	require.NoError(t, err)
	_, _, err = store.SubscribeFromWallet(ctx, u.ID, plan.ID, nil)
	require.NoError(t, err)
	for i, model := range []string{"gpt-a", "gpt-a", "gpt-b"} {
		_, err = store.SettleUsage(ctx, UsageSettlement{
			UsageLogID: 100 + i, RequestID: 200 + i, UserID: u.ID, ModelID: model,
			PromptTokens: 10, CompletionTokens: 5, CachedTokens: 1, UpstreamCostMicro: 777_777, RetailChargeMicro: 2_000_000,
		})
		require.NoError(t, err)
	}
	require.NoError(t, store.InsertLegalAcceptances(ctx, u.ID, "en", map[string]int{"terms": 1}))

	w := serveJSONValue(t, newContentRouter(f.svc, u), http.MethodGet, "/admin/commercial/account/export", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Header().Get("Content-Disposition"), "attachment;")
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	body := w.Body.String()
	require.NotContains(t, body, key.Key, "API key values are never exported")
	require.NotContains(t, body, "777777", "the upstream cost price is the operator's")

	var got AccountExport
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.Equal(t, u.ID, got.Account.ID)
	require.Equal(t, "me@example.com", got.Account.Email)
	require.Len(t, got.Account.OIDCIdentities, 1)
	require.Equal(t, "me@idp.example.com", got.Account.OIDCIdentities[0].Email)
	require.Equal(t, int64(3_000_000), got.Wallet.BalanceMicro, "9 USD top-up, 1 USD plan, 5 USD usage beyond the plan quota")
	types := []string{}
	for _, e := range got.Ledger {
		types = append(types, e.EntryType)
	}
	require.Equal(t, []string{LedgerTypeTopup, LedgerTypePlanPurchase}, types, "per-request usage is summarized, not listed")
	require.Len(t, got.Orders, 1)
	require.Len(t, got.Subscriptions, 1)
	require.Equal(t, "starter", got.Subscriptions[0].PlanSlug)
	require.Len(t, got.APIKeys, 1)
	require.Equal(t, key.ID, got.APIKeys[0].ID)
	require.Len(t, got.LegalAcceptances, 1)

	month := time.Now().UTC().Format("2006-01")
	require.Equal(t, []UsageSummaryRow{
		{
			Month: month, ModelID: "gpt-a", Requests: 2, PromptTokens: 20, CompletionTokens: 10, CachedTokens: 2,
			RetailChargeMicro: 4_000_000, WalletDeductedMicro: 3_000_000,
		},
		{
			Month: month, ModelID: "gpt-b", Requests: 1, PromptTokens: 10, CompletionTokens: 5, CachedTokens: 1,
			RetailChargeMicro: 2_000_000, WalletDeductedMicro: 2_000_000,
		},
	}, got.UsageSummary, "the plan quota covers the first 1 USD of gpt-a")
}

// enableTestMFA turns two-factor authentication on for userID with secret and one recovery code hash.
func enableTestMFA(t *testing.T, store *Store, userID int, secret, codeHash string) {
	t.Helper()
	ctx, now := context.Background(), time.Now().UTC()
	saved, err := store.SaveUserMFASetup(ctx, userID, secret, now)
	require.NoError(t, err)
	require.True(t, saved)
	enabled, err := store.EnableUserMFA(ctx, userID, secret, 1, []recoveryCode{{Hash: codeHash}}, now)
	require.NoError(t, err)
	require.True(t, enabled)
}

func TestExportAccountData_ChargesRefundsMFAAndDailyCap(t *testing.T) {
	f := newAccountDataFixture(t)
	ctx := context.Background()
	u := f.user(t, "charged@example.com", false)
	other := f.user(t, "other@example.com", false)
	store := f.svc.store
	fund(t, store, u.ID, 10_000_000)

	_, _, err := store.ChargeRequest(ctx, RequestCharge{
		Key: "req:301", Kind: chargeKindPerCall, RequestID: 301, UserID: u.ID,
		ModelID: "img", Units: 1, RetailChargeMicro: 70_000,
	})
	require.NoError(t, err)
	id, _, err := store.InsertPendingEstimate(ctx, RequestCharge{
		Key: "req:302", RequestID: 302, UserID: u.ID, ModelID: "m",
		RetailChargeMicro: 90_000,
	}, time.Now())
	require.NoError(t, err)
	_, charged, err := store.ChargeDueEstimate(ctx, id, "", nil)
	require.NoError(t, err)
	require.True(t, charged)
	_, _, err = store.InsertPendingEstimate(ctx, RequestCharge{
		Key: "req:303", RequestID: 303, UserID: u.ID, ModelID: "m",
		RetailChargeMicro: 50_000,
	}, time.Now().Add(time.Hour))
	require.NoError(t, err) // not charged yet: not exported

	for _, o := range []Order{
		{OrderNo: "ORD-EXP-RF-1", UserID: u.ID, Provider: "sandbox", AmountMicro: 2_000_000, Currency: "USD"},
		{OrderNo: "ORD-EXP-RF-2", UserID: other.ID, Provider: "sandbox", AmountMicro: 2_000_000, Currency: "USD"},
	} {
		ord := paidTestOrder(t, store, nil, o)
		_, _, err = store.BeginRefund(ctx, refundStart{
			OrderNo: ord.OrderNo, RefundNo: "RF-" + ord.OrderNo, AmountMicro: 500_000,
			Reason: "asked by the user", Offline: true, CreatedBy: 1,
		})
		require.NoError(t, err)
	}
	enableTestMFA(t, store, u.ID, "enc:v1:TOTPSECRETVALUE", "RECOVERYHASHVALUE")
	require.NoError(t, store.SetDailySpendCap(ctx, u.ID, lo.ToPtr(int64(3_000_000))))

	w := serveJSONValue(t, newContentRouter(f.svc, u), http.MethodGet, "/admin/commercial/account/export", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "TOTPSECRETVALUE", "the second factor's secret is never exported")
	require.NotContains(t, w.Body.String(), "RECOVERYHASHVALUE")
	var got AccountExport
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))

	require.Len(t, got.RequestCharges, 2)
	require.Equal(t, chargeKindPerCall, got.RequestCharges[0].Type)
	require.EqualValues(t, 301, got.RequestCharges[0].RequestID)
	require.Equal(t, int64(70_000), got.RequestCharges[0].WalletPaidMicro)
	require.Equal(t, "wallet", got.RequestCharges[0].PaidFrom)
	require.Equal(t, chargeKindEstimate, got.RequestCharges[1].Type)
	require.True(t, got.RequestCharges[1].Estimated)

	require.Len(t, got.Refunds, 1, "only the refunds of the user's own orders")
	require.Equal(t, "RF-ORD-EXP-RF-1", got.Refunds[0].RefundNo)
	require.Equal(t, int64(500_000), got.Refunds[0].AmountMicro)
	require.Equal(t, RefundStatusSucceeded, got.Refunds[0].Status)
	require.NotContains(t, w.Body.String(), "rebate_reversed_micro")

	require.True(t, got.MFA.Enabled)
	require.Equal(t, 1, got.MFA.RecoveryCodesRemaining)
	require.NotNil(t, got.DailySpendCap)
	require.Equal(t, lo.ToPtr(int64(3_000_000)), got.DailySpendCap.DailySpendCapMicro)
	require.Equal(t, int64(3_000_000), got.DailySpendCap.EffectiveDailySpendCapMicro)
}

func TestDeleteAccount(t *testing.T) {
	f := newAccountDataFixture(t)
	ctx := context.Background()
	bypass := authz.WithTestBypass(ctx)
	u := f.user(t, "leaver@example.com", false)
	other := f.user(t, "stays@example.com", false)
	userKey, personalKey, otherKey := f.apiKey(t, u, apikey.TypeUser), f.apiKey(t, u, apikey.TypePersonal), f.apiKey(t, other, apikey.TypeUser)
	f.client.OIDCIdentity.Create().SetIssuer("https://idp.example.com").SetSubject("sub-1").SetUserID(u.ID).SaveX(bypass)
	store := f.svc.store
	before, err := store.EnsureWallet(ctx, u.ID, 0, nil)
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, u.ID, 5_000_000, LedgerTypeTopup, "topup:1", "test top-up", true, false)
	require.NoError(t, err)
	_, err = store.CreateEmailCode(ctx, u.Email, EmailPurposeResetPassword, "203.0.113.9", time.Minute)
	require.NoError(t, err)
	_, err = f.svc.authService.AuthenticateAPIKey(ctx, userKey.Key)
	require.NoError(t, err, "the key works and is now cached")
	enableTestMFA(t, store, u.ID, "enc:v1:LEAVERSECRET", "LEAVERHASH")
	enableTestMFA(t, store, other.ID, "enc:v1:STAYSSECRET", "STAYSHASH")

	router := newContentRouter(f.svc, u)
	deleteAccount := func(body map[string]any) (int, map[string]any) {
		w := serveJSONValue(t, router, http.MethodPost, "/admin/commercial/account/delete", body)
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return w.Code, resp
	}
	code, resp := deleteAccount(map[string]any{"password": "wrong"})
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "invalid_password", resp["code"])
	code, resp = deleteAccount(map[string]any{"password": "password-1"})
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, "balance_remaining", resp["code"])
	require.EqualValues(t, 5_000_000, resp["balance_micro"])
	require.Equal(t, false, resp["active_subscription"])
	require.Equal(t, u.Email, f.client.User.GetX(bypass, u.ID).Email, "nothing changes until the balance is given up")

	code, resp = deleteAccount(map[string]any{"password": "password-1", "confirm_forfeit": true})
	require.Equal(t, http.StatusOK, code, resp)
	require.EqualValues(t, 5_000_000, resp["forfeited_micro"])

	wallet, err := store.GetWallet(ctx, u.ID)
	require.NoError(t, err)
	require.Zero(t, wallet.BalanceMicro)
	require.NotEqual(t, before.InviteCode, wallet.InviteCode, "the old invite code stops working")
	closure, _, err := store.ListLedger(ctx, u.ID, LedgerTypeAccountClosure, 10, 0)
	require.NoError(t, err)
	require.Len(t, closure, 1)
	require.Equal(t, int64(-5_000_000), closure[0].DeltaMicro)
	require.Zero(t, closure[0].BalanceAfterMicro)

	gone := f.client.User.GetX(bypass, u.ID)
	require.True(t, strings.HasPrefix(gone.Email, "deleted-"+strconv.Itoa(u.ID)+"-"), gone.Email)
	require.True(t, strings.HasSuffix(gone.Email, "@deleted.invalid"), gone.Email)
	require.Equal(t, user.StatusDeactivated, gone.Status)
	require.Empty(t, gone.FirstName)
	require.Empty(t, gone.LastName)
	require.Error(t, biz.VerifyPassword(gone.Password, "password-1"))
	_, err = f.svc.authService.AuthenticateUser(ctx, u.Email, "password-1")
	require.Error(t, err)
	exists, err := f.client.OIDCIdentity.Query().Where(oidcidentity.UserIDEQ(u.ID)).Exist(schematype.SkipSoftDelete(bypass))
	require.NoError(t, err)
	require.False(t, exists, "the SSO link is removed for good")

	require.Equal(t, apikey.StatusArchived, f.client.APIKey.GetX(bypass, userKey.ID).Status)
	require.Equal(t, apikey.StatusArchived, f.client.APIKey.GetX(bypass, personalKey.ID).Status)
	require.Equal(t, apikey.StatusEnabled, f.client.APIKey.GetX(bypass, otherKey.ID).Status)
	require.Eventually(t, func() bool {
		_, err := f.svc.authService.AuthenticateAPIKey(ctx, userKey.Key)
		return err != nil
	}, 5*time.Second, 10*time.Millisecond, "the cached key stops working")

	_, err = store.GetUserMFA(ctx, u.ID)
	require.ErrorIs(t, err, ErrNotFound, "the second factor's secret and recovery codes are deleted")
	_, err = store.GetUserMFA(ctx, other.ID)
	require.NoError(t, err)

	revocations, err := store.ListSessionRevocations(ctx, time.Time{})
	require.NoError(t, err)
	require.Len(t, revocations, 1)
	require.Equal(t, u.ID, revocations[0].UserID)
	require.Zero(t, revocations[0].KeptAuthTime, "every session ends, the one that asked included")
	var codes int
	require.NoError(t, store.db.QueryRowContext(ctx, store.rebind(`SELECT COUNT(*) FROM commercial_email_codes WHERE email = ?`), u.Email).Scan(&codes))
	require.Zero(t, codes)

	audits, _, err := store.ListAuditLogs(ctx, "account.delete", 10, 0)
	require.NoError(t, err)
	require.Len(t, audits, 1)
	require.Equal(t, strconv.Itoa(u.ID), audits[0].TargetID)
	require.Equal(t, u.ID, audits[0].ActorUserID)
	require.JSONEq(t, `{"forfeited_micro":5000000}`, string(audits[0].Detail))

	again := f.user(t, u.Email, false)
	require.NotEqual(t, u.ID, again.ID, "the address can sign up again")
}

func TestDeleteAccountGuards(t *testing.T) {
	f := newAccountDataFixture(t)
	ctx := context.Background()
	bypass := authz.WithTestBypass(ctx)
	store := f.svc.store

	owner := f.user(t, "owner@example.com", true)
	w := serveJSONValue(t, newContentRouter(f.svc, owner), http.MethodPost, "/admin/commercial/account/delete", map[string]any{"password": "password-1"})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), `"owner_account"`)

	sso := f.client.User.Create().SetEmail("sso@example.com").SetPassword(biz.OIDC_ONLY_PLACEHOLDER).SaveX(bypass)
	w = serveJSONValue(t, newContentRouter(f.svc, sso), http.MethodPost, "/admin/commercial/account/delete", map[string]any{"password": biz.OIDC_ONLY_PLACEHOLDER})
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), `"password_not_set"`)

	// A plan bought with the whole balance still needs the confirmation.
	planned := f.user(t, "planned@example.com", false)
	_, err := store.EnsureWallet(ctx, planned.ID, 0, nil)
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, planned.ID, 1_000_000, LedgerTypeTopup, "topup:2", "test top-up", true, false)
	require.NoError(t, err)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "pro", NameEn: "Pro", PriceMicro: 1_000_000, DurationDays: 30, AllowedModels: []string{}, Enabled: true})
	require.NoError(t, err)
	_, _, err = store.SubscribeFromWallet(ctx, planned.ID, plan.ID, nil)
	require.NoError(t, err)
	router := newContentRouter(f.svc, planned)
	w = serveJSONValue(t, router, http.MethodPost, "/admin/commercial/account/delete", map[string]any{"password": "password-1"})
	require.Equal(t, http.StatusConflict, w.Code)
	require.Contains(t, w.Body.String(), `"active_subscription":true`)
	sub, err := store.GetActiveSubscription(ctx, planned.ID, nil)
	require.NoError(t, err)
	require.NotNil(t, sub, "a refused deletion leaves the plan alone")

	w = serveJSONValue(t, router, http.MethodPost, "/admin/commercial/account/delete", map[string]any{"password": "password-1", "confirm_forfeit": true})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `{"ok":true,"forfeited_micro":0}`, w.Body.String())
	sub, err = store.GetActiveSubscription(ctx, planned.ID, nil)
	require.NoError(t, err)
	require.Nil(t, sub)
	closure, _, err := store.ListLedger(ctx, planned.ID, LedgerTypeAccountClosure, 10, 0)
	require.NoError(t, err)
	require.Empty(t, closure, "nothing to forfeit, nothing to record")

	disabled := NewService(Config{}, newTestStore(t), nil, nil, nil, nil, nil, "")
	_, err = disabled.DeleteAccount(ctx, planned.ID, DeleteAccountInput{Password: "x"})
	require.ErrorIs(t, err, ErrCommercialDisabled)
	_, err = disabled.ExportAccountData(ctx, planned.ID)
	require.ErrorIs(t, err, ErrCommercialDisabled)
}

func TestEmailCodesExpireFromStorage(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	_, err := store.db.ExecContext(ctx, store.rebind(`INSERT INTO commercial_email_codes
		(email, purpose, code_hash, ip, attempts, expires_at, created_at) VALUES (?, ?, ?, ?, 0, ?, ?)`),
		"old@example.com", EmailPurposeRegister, "x", "198.51.100.1", time.Now().UTC().Add(-8*24*time.Hour), time.Now().UTC().Add(-8*24*time.Hour))
	require.NoError(t, err)
	_, err = store.CreateEmailCode(ctx, "new@example.com", EmailPurposeRegister, "198.51.100.2", time.Minute)
	require.NoError(t, err)
	var emails []string
	rows, err := store.db.QueryContext(ctx, `SELECT email FROM commercial_email_codes`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var e string
		require.NoError(t, rows.Scan(&e))
		emails = append(emails, e)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"new@example.com"}, emails, "codes that expired a week ago are deleted")
}
