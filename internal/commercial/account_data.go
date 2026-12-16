// 职责: 实现用户自助导出个人数据（JSON）与注销账号：注销要密码确认，有余额或有效套餐时须显式放弃；注销会结清钱包、归档 API Key、匿名化并停用账号、吊销全部会话、删除两步验证。
// 关联文件:
//   internal/commercial/handlers_accounts.go
//   internal/commercial/sessions.go
//   internal/commercial/store_wallet.go
//   internal/server/biz/user.go
//   internal/server/biz/api_key.go
// 注意事项:
//   财务与举证记录（钱包、流水、订单、订阅、结算、返佣、兑换领取、条款同意、审计、审核命中）只按 user_id 关联，本身不存邮箱姓名；
//   注销时清掉用户行上的个人信息、删掉验证码行（带邮箱和 IP），这些记录就只连到一个匿名账号。保留原因见 DeleteAccount 的注释。
//   顺序保证可重试：先结清钱包、归档 Key，最后匿名化账号；中途失败时账号仍能登录，用户再提交一次即可。
//   结清钱包先锁钱包行再取消订阅，与扣费、开通套餐的加锁顺序一致，反过来会在 PostgreSQL/MySQL 上死锁。
//   结清后钱包邀请码换成 CLOSED 前缀（closedInviteCodePrefix），核销告警和返佣靠它认出已注销账号，不能改前缀。
//   上游 API Key 鉴权不检查创建者状态，所以必须归档 Key，只停用账号挡不住 Key 调用。
//   导出两步验证只给状态，不含密钥和恢复码；退款不含 Owner 账号、渠道失败原文和邀请人的返佣冲回。
//   导出不逐条列 usage 流水（重度用户可达百万行），按月份和模型汇总；SQLite 下商业库只有一个连接，导出期间其他商业查询会排队，所以按用户限流。
//   按月分桶复用 store_reports.go 的 reportRange.dayBucket，SQL 里只比较 UTC 时刻，不用各方言的日期函数。

package commercial

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/oidcidentity"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

const (
	// LedgerTypeAccountClosure records the balance a user gave up when deleting the account.
	LedgerTypeAccountClosure = "account_closure"

	accountExportLimitPerHour = 5
	accountDeleteLimitPerHour = 5
)

var (
	ErrInvalidPassword = errors.New("the password is incorrect")
	ErrPasswordNotSet  = errors.New("this account signs in with SSO and has no password; set a password first")
	ErrOwnerAccount    = errors.New("a system owner account cannot be deleted; transfer ownership first")
)

// BalanceRemainingError stops an account deletion that would give up money or a plan without confirm_forfeit.
type BalanceRemainingError struct {
	BalanceMicro       int64
	ActiveSubscription bool
}

func (e *BalanceRemainingError) Error() string {
	return "the account still has a balance or an active plan: request a refund first, or confirm that you give it up"
}

// AccountExport is the body of GET /admin/commercial/account/export.
type AccountExport struct {
	ExportedAt       time.Time          `json:"exported_at"`
	Account          ExportedAccount    `json:"account"`
	Wallet           *Wallet            `json:"wallet"`
	Ledger           []LedgerEntry      `json:"ledger"` // every entry except per-request usage, which usage_summary totals
	Orders           []Order            `json:"orders"`
	Subscriptions    []UserSubscription `json:"subscriptions"`
	APIKeys          []ExportedAPIKey   `json:"api_keys"`
	UsageSummary     []UsageSummaryRow  `json:"usage_summary"`
	RequestCharges   []UserCharge       `json:"request_charges"` // per-call and estimated charges, which usage_summary leaves out
	Refunds          []ExportedRefund   `json:"refunds"`
	MFA              MFAStatus          `json:"mfa"` // never the secret or the recovery codes
	DailySpendCap    *DailySpendCap     `json:"daily_spend_cap"`
	LegalAcceptances []LegalAcceptance  `json:"legal_acceptances"`
}

// ExportedRefund is a refund of one of the user's orders. It leaves out the Owner who issued it, the gateway's
// failure text and the rebate taken back from the inviter.
type ExportedRefund struct {
	OrderNo             string    `json:"order_no"`
	RefundNo            string    `json:"refund_no"`
	Provider            string    `json:"provider"`
	AmountMicro         int64     `json:"amount_micro"`
	AmountCNYCents      int64     `json:"amount_cny_cents"`
	AmountUSDCents      int64     `json:"amount_usd_cents"`
	Status              string    `json:"status"`
	ProviderRefundID    string    `json:"provider_refund_id"`
	Reason              string    `json:"reason"`
	Offline             bool      `json:"offline"`
	WalletDeductedMicro int64     `json:"wallet_deducted_micro"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type ExportedAccount struct {
	ID             int                `json:"id"`
	Email          string             `json:"email"`
	FirstName      string             `json:"first_name"`
	LastName       string             `json:"last_name"`
	PreferLanguage string             `json:"prefer_language"`
	Avatar         string             `json:"avatar,omitempty"`
	CreatedAt      time.Time          `json:"created_at"`
	OIDCIdentities []ExportedIdentity `json:"oidc_identities"`
}

type ExportedIdentity struct {
	Issuer      string     `json:"issuer"`
	IdpName     string     `json:"idp_name"`
	Email       string     `json:"email"`
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// ExportedAPIKey describes a key without its secret value.
type ExportedAPIKey struct {
	ID        int       `json:"id"`
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	Status    string    `json:"status"`
	ProjectID int       `json:"project_id"`
	Scopes    []string  `json:"scopes"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// UsageSummaryRow totals the charged requests of one model in one UTC month.
type UsageSummaryRow struct {
	Month               string `json:"month"` // YYYY-MM, UTC
	ModelID             string `json:"model_id"`
	Requests            int64  `json:"requests"`
	PromptTokens        int64  `json:"prompt_tokens"`
	CompletionTokens    int64  `json:"completion_tokens"`
	CachedTokens        int64  `json:"cached_tokens"`
	RetailChargeMicro   int64  `json:"retail_charge_micro"`
	WalletDeductedMicro int64  `json:"wallet_deducted_micro"` // the rest of retail_charge_micro came from plan quota
}

// DeleteAccountInput is the body of POST /admin/commercial/account/delete.
type DeleteAccountInput struct {
	Password string `json:"password" binding:"required"`
	// ConfirmForfeit gives up a positive balance and any active plan; without it they fail with balance_remaining.
	ConfirmForfeit bool `json:"confirm_forfeit"`
}

// ExportAccountData collects the caller's own data. It never includes API key values or upstream costs.
func (s *Service) ExportAccountData(ctx context.Context, userID int) (*AccountExport, error) {
	if !s.cfg.Enabled {
		return nil, ErrCommercialDisabled
	}
	if s.entClient == nil {
		return nil, errors.New("account export is not wired: missing ent client")
	}
	if err := s.checkRateLimits(ctx, rateBudget{"account-export:" + strconv.Itoa(userID), accountExportLimitPerHour, time.Hour}); err != nil {
		return nil, err
	}
	out := &AccountExport{ExportedAt: time.Now().UTC(), APIKeys: []ExportedAPIKey{}, Orders: []Order{}}
	err := authz.RunWithSystemBypassVoid(ctx, "commercial-export-account", func(bctx context.Context) error {
		u, err := s.entClient.User.Query().Where(user.IDEQ(userID)).WithOidcIdentities().Only(bctx)
		if err != nil {
			return err
		}
		out.Account = ExportedAccount{
			ID: u.ID, Email: u.Email, FirstName: u.FirstName, LastName: u.LastName,
			PreferLanguage: u.PreferLanguage, Avatar: u.Avatar, CreatedAt: u.CreatedAt, OIDCIdentities: []ExportedIdentity{},
		}
		for _, id := range u.Edges.OidcIdentities {
			out.Account.OIDCIdentities = append(out.Account.OIDCIdentities, ExportedIdentity{
				Issuer: id.Issuer, IdpName: id.IdpName, Email: id.Email, LastLoginAt: id.LastLoginAt, CreatedAt: id.CreatedAt,
			})
		}
		keys, err := s.entClient.APIKey.Query().Where(apikey.UserIDEQ(userID)).Order(ent.Asc(apikey.FieldID)).All(bctx)
		if err != nil {
			return err
		}
		for _, k := range keys {
			out.APIKeys = append(out.APIKeys, ExportedAPIKey{
				ID: k.ID, Name: k.Name, Type: string(k.Type), Status: string(k.Status),
				ProjectID: k.ProjectID, Scopes: k.Scopes, CreatedAt: k.CreatedAt, UpdatedAt: k.UpdatedAt,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	switch w, err := s.store.GetWallet(ctx, userID); {
	case err == nil:
		out.Wallet = w
	case !errors.Is(err, ErrNotFound):
		return nil, err
	}
	for offset := 0; ; offset += 200 {
		page, total, err := s.store.ListOrders(ctx, &userID, "", 200, offset)
		if err != nil {
			return nil, err
		}
		out.Orders = append(out.Orders, page...)
		if len(page) == 0 || int64(len(out.Orders)) >= total {
			break
		}
	}
	if out.Ledger, err = s.store.listLedgerExcept(ctx, userID, LedgerTypeUsage); err != nil {
		return nil, err
	}
	if out.Subscriptions, err = s.store.listSubscriptions(ctx, userID); err != nil {
		return nil, err
	}
	if out.UsageSummary, err = s.store.usageSummary(ctx, userID); err != nil {
		return nil, err
	}
	if out.RequestCharges, err = s.store.listRequestCharges(ctx, userID); err != nil {
		return nil, err
	}
	if out.Refunds, err = s.store.listUserRefunds(ctx, userID); err != nil {
		return nil, err
	}
	if out.MFA, err = s.MFAStatus(ctx, userID); err != nil {
		return nil, err
	}
	if out.DailySpendCap, err = s.DailySpendCap(ctx, userID); err != nil {
		return nil, err
	}
	if out.LegalAcceptances, err = s.store.ListLegalAcceptances(ctx, userID); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteAccount closes userID's account after checking the password:
//   - a positive balance is forfeited with an account_closure ledger entry and active plans are cancelled
//     (both need ConfirmForfeit); the invite code is replaced so nobody can sign up under it any more;
//   - every API key the user created is archived;
//   - the user row is anonymized (email deleted-<id>-<random>@deleted.invalid, names and avatar cleared,
//     unknown random password, OIDC links removed) and deactivated, so the email can sign up again;
//   - every session is revoked, the two-factor secret and recovery codes are deleted, and so are pending email
//     codes for the address.
//
// Kept, tied only to the anonymized user ID: wallet, ledger, orders, subscriptions, usage settlements, rebates
// and redeem claims (reconciliation with payment providers, refunds, chargebacks and accounting); legal
// acceptances (proof of what was agreed to); audit logs and moderation hits (abuse investigation); the session
// revocation row (it keeps old tokens out). Upstream request and usage logs, which can hold prompts, client IPs
// and user agents, follow the system's data retention settings: network logs must be kept for a period, and the
// operator controls that cleanup.
func (s *Service) DeleteAccount(ctx context.Context, userID int, in DeleteAccountInput) (int64, error) {
	if !s.cfg.Enabled {
		return 0, ErrCommercialDisabled
	}
	if err := s.checkRateLimits(ctx, rateBudget{"account-delete:" + strconv.Itoa(userID), accountDeleteLimitPerHour, time.Hour}); err != nil {
		return 0, err
	}
	if s.entClient == nil || s.authService == nil || s.authService.UserService == nil || s.authService.APIKeyService == nil {
		return 0, errors.New("account deletion is not wired: missing ent client or auth services")
	}
	u, err := authz.RunWithSystemBypass(ctx, "commercial-close-account-load", func(bctx context.Context) (*ent.User, error) {
		return s.entClient.User.Get(bctx, userID)
	})
	if err != nil {
		return 0, err
	}
	if u.IsOwner {
		return 0, ErrOwnerAccount
	}
	switch err := biz.VerifyPassword(u.Password, in.Password); {
	case errors.Is(err, biz.ErrOIDCLoginRequired):
		return 0, ErrPasswordNotSet
	case err != nil:
		return 0, ErrInvalidPassword
	}

	forfeited, err := s.store.CloseWallet(ctx, userID, in.ConfirmForfeit)
	if err != nil {
		return 0, err
	}
	if err := s.archiveAPIKeys(ctx, u); err != nil {
		return 0, fmt.Errorf("archive api keys: %w", err)
	}
	if err := s.anonymizeUser(ctx, userID); err != nil {
		return 0, fmt.Errorf("anonymize user: %w", err)
	}
	// The account is already deactivated, which upstream JWT checks also reject.
	if err := s.revokeSessions(ctx, userID, time.Time{}); err != nil {
		log.Error(ctx, "failed to revoke sessions of a deleted account", log.Int("user_id", userID), log.Cause(err))
		s.Alerter().Notify(ctx, "session_revoke_failed", "account_delete", map[string]any{"user_id": userID, "error": err.Error()})
	}
	// After the anonymization, so a failed deletion cannot leave a live account without its second factor.
	if _, err := s.store.DeleteUserMFA(ctx, userID); err != nil {
		log.Error(ctx, "failed to delete two-factor settings of a deleted account", log.Int("user_id", userID), log.Cause(err))
		s.Alerter().Notify(ctx, "account_cleanup_failed", "mfa", map[string]any{"user_id": userID, "error": err.Error()})
	}
	if err := s.store.DeleteEmailCodes(ctx, normalizeEmail(u.Email)); err != nil {
		log.Warn(ctx, "failed to delete email codes of a deleted account", log.Int("user_id", userID), log.Cause(err))
	}
	s.Audit(ctx, "account.delete", "user", strconv.Itoa(userID), map[string]any{"forfeited_micro": forfeited})
	log.Info(ctx, "commercial account deleted", log.Int("user_id", userID), log.Int64("forfeited_micro", forfeited))
	return forfeited, nil
}

// archiveAPIKeys archives every key u created. Upstream drops the cached keys, on other replicas too.
func (s *Service) archiveAPIKeys(ctx context.Context, u *ent.User) error {
	return authz.RunWithSystemBypassVoid(ctx, "commercial-close-account-keys", func(bctx context.Context) error {
		ids, err := s.entClient.APIKey.Query().
			Where(apikey.UserIDEQ(u.ID), apikey.TypeNEQ(apikey.TypeNoauth), apikey.StatusNEQ(apikey.StatusArchived)).
			IDs(bctx)
		if err != nil || len(ids) == 0 {
			return err
		}
		// Personal keys may only be archived by their creator, which the request already is.
		return s.authService.APIKeyService.BulkArchiveAPIKeys(contexts.WithUser(bctx, u), ids)
	})
}

func (s *Service) anonymizeUser(ctx context.Context, userID int) error {
	random := make([]byte, 40)
	if _, err := rand.Read(random); err != nil {
		return err
	}
	email := fmt.Sprintf("deleted-%d-%s@deleted.invalid", userID, hex.EncodeToString(random[:8]))
	password := hex.EncodeToString(random[8:])
	return authz.RunWithSystemBypassVoid(ctx, "commercial-close-account", func(bctx context.Context) error {
		tx, err := s.entClient.Tx(bctx)
		if err != nil {
			return err
		}
		txCtx := ent.NewContext(ent.NewTxContext(bctx, tx), tx.Client())
		err = tx.User.UpdateOneID(userID).SetEmail(email).SetFirstName("").SetLastName("").ClearAvatar().
			SetStatus(user.StatusDeactivated).Exec(txCtx)
		if err == nil {
			// Nobody learns this password; ResetPassword also drops the cached user once the transaction commits.
			err = s.authService.UserService.ResetPassword(txCtx, userID, password)
		}
		if err == nil {
			// Physically: a soft-deleted link would keep the issuer, subject and email.
			_, err = tx.OIDCIdentity.Delete().Where(oidcidentity.UserIDEQ(userID)).Exec(schematype.SkipSoftDelete(txCtx))
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		s.HandleUserDeactivated(ctx, userID)
		return nil
	})
}

// closedInviteCodePrefix starts the invite code CloseWallet gives the wallet of a deleted account; generated
// invite codes start with AR.
const closedInviteCodePrefix = "CLOSED"

// closed reports whether w belongs to a deleted account.
func (w *Wallet) closed() bool { return strings.HasPrefix(w.InviteCode, closedInviteCodePrefix) }

// CloseWallet cancels the active plans of userID, forfeits a positive balance with an account_closure ledger
// entry and replaces the invite code with an unguessable one. Without allowForfeit, a positive balance or an
// active plan fails with *BalanceRemainingError and nothing changes. A negative balance stays as owed.
func (s *Store) CloseWallet(ctx context.Context, userID int, allowForfeit bool) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()

	// The wallet before subscriptions, the order usage charges and plan purchases lock them in (lockWalletTx).
	lock := ""
	if s.dialect != "sqlite3" {
		lock = " FOR UPDATE"
	}
	var balance int64
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT balance_micro FROM commercial_wallets WHERE user_id = ?`+lock), userID).Scan(&balance)
	hasWallet := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE commercial_user_subscriptions SET status = ?, updated_at = ?
		WHERE user_id = ? AND status = ? AND expires_at > ?`), SubStatusCancelled, now, userID, SubStatusActive, now)
	if err != nil {
		return 0, err
	}
	activeSubs, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	forfeited := max(balance, 0)
	if !allowForfeit && (forfeited > 0 || activeSubs > 0) {
		return 0, &BalanceRemainingError{BalanceMicro: forfeited, ActiveSubscription: activeSubs > 0}
	}
	if hasWallet {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE commercial_wallets SET balance_micro = balance_micro - ?,
			invite_code = ?, updated_at = ? WHERE user_id = ?`), forfeited, generateCode(closedInviteCodePrefix, 16), now, userID); err != nil {
			return 0, err
		}
	}
	if forfeited > 0 {
		if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
			UserID:            userID,
			EntryType:         LedgerTypeAccountClosure,
			DeltaMicro:        -forfeited,
			BalanceAfterMicro: 0,
			RefID:             fmt.Sprintf("account_closure:%d", userID),
			Note:              "Balance forfeited on account deletion",
			CreatedAt:         now,
		}); err != nil {
			return 0, err
		}
	}
	return forfeited, tx.Commit()
}

// listLedgerExcept returns every ledger entry of userID except those of entryType, oldest first. It leaves out
// upstream_cost_micro, which is the operator's cost price.
func (s *Store) listLedgerExcept(ctx context.Context, userID int, entryType string) ([]LedgerEntry, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT id, user_id, entry_type, delta_micro, balance_after_micro, retail_charge_micro,
		       currency, ref_id, model_id, request_id, usage_log_id, note, created_at
		FROM commercial_ledger_entries WHERE user_id = ? AND entry_type <> ? ORDER BY id`), userID, entryType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LedgerEntry{}
	for rows.Next() {
		var e LedgerEntry
		if err := rows.Scan(&e.ID, &e.UserID, &e.EntryType, &e.DeltaMicro, &e.BalanceAfterMicro, &e.RetailChargeMicro,
			&e.Currency, &e.RefID, &e.ModelID, &e.RequestID, &e.UsageLogID, &e.Note, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// listRequestCharges returns the per-call and estimated charges that stand against userID, oldest first.
// ponytail: one row per charge; total them by month like usageSummary if per-call users reach millions of rows.
func (s *Store) listRequestCharges(ctx context.Context, userID int) ([]UserCharge, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT c.kind, c.id, c.created_at, c.model_id, c.request_id, c.retail_charge_micro, c.sub_deducted_micro, c.wallet_deducted_micro
		FROM commercial_request_charges c WHERE c.user_id = ? AND `+standingCharge+` ORDER BY c.id`), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserCharge{}
	for rows.Next() {
		var c UserCharge
		if err := rows.Scan(&c.Type, &c.ID, &c.CreatedAt, &c.Model, &c.RequestID, &c.RetailChargeMicro,
			&c.PlanPaidMicro, &c.WalletPaidMicro); err != nil {
			return nil, err
		}
		c.Estimated = c.Type == chargeKindEstimate
		c.PaidFrom = paidFrom(c.PlanPaidMicro, c.WalletPaidMicro)
		out = append(out, c)
	}
	return out, rows.Err()
}

// listUserRefunds returns the refunds of userID's orders, oldest first.
func (s *Store) listUserRefunds(ctx context.Context, userID int) ([]ExportedRefund, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT r.order_no, r.refund_no, r.provider, r.amount_micro, r.amount_cny_cents, r.amount_usd_cents, r.status,
		       r.provider_refund_id, r.reason, r.offline, r.wallet_deducted_micro, r.created_at, r.updated_at
		FROM commercial_refunds r JOIN commercial_orders o ON o.order_no = r.order_no
		WHERE o.user_id = ? ORDER BY r.id`), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExportedRefund{}
	for rows.Next() {
		var r ExportedRefund
		if err := rows.Scan(&r.OrderNo, &r.RefundNo, &r.Provider, &r.AmountMicro, &r.AmountCNYCents, &r.AmountUSDCents, &r.Status,
			&r.ProviderRefundID, &r.Reason, &r.Offline, &r.WalletDeductedMicro, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// listSubscriptions returns every subscription of userID, oldest first; deleted plans leave the names empty.
func (s *Store) listSubscriptions(ctx context.Context, userID int) ([]UserSubscription, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT s.id, s.user_id, s.plan_id, COALESCE(p.slug, ''), COALESCE(p.name_zh, ''), COALESCE(p.name_en, ''),
		       COALESCE(p.daily_quota_micro, 0), COALESCE(p.monthly_quota_micro, 0),
		       s.status, s.started_at, s.expires_at, s.daily_used_micro, s.daily_reset_at, s.period_used_micro,
		       s.created_at, s.updated_at
		FROM commercial_user_subscriptions s LEFT JOIN commercial_plans p ON p.id = s.plan_id
		WHERE s.user_id = ? ORDER BY s.id`), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserSubscription{}
	for rows.Next() {
		var sub UserSubscription
		if err := rows.Scan(&sub.ID, &sub.UserID, &sub.PlanID, &sub.PlanSlug, &sub.PlanNameZh, &sub.PlanNameEn,
			&sub.DailyQuotaMicro, &sub.MonthlyQuotaMicro, &sub.Status, &sub.StartedAt, &sub.ExpiresAt, &sub.DailyUsedMicro, &sub.DailyResetAt, &sub.PeriodUsedMicro,
			&sub.CreatedAt, &sub.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// usageSummary totals the charged requests of userID by UTC month and model, from the usage ledger entries
// (indexed by user) joined to their settlements for token counts. Free requests have no ledger entry.
// Months are cut like report days: their UTC starts are computed here and SQL only compares instants.
func (s *Store) usageSummary(ctx context.Context, userID int) ([]UsageSummaryRow, error) {
	out := []UsageSummaryRow{}
	var first time.Time
	err := s.db.QueryRowContext(ctx, s.rebind(`
		SELECT created_at FROM commercial_ledger_entries WHERE user_id = ? AND entry_type = ? ORDER BY created_at LIMIT 1`),
		userID, LedgerTypeUsage).Scan(&first)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	months := reportRange{zone: time.UTC}
	first = first.UTC()
	for m, now := time.Date(first.Year(), first.Month(), 1, 0, 0, 0, 0, time.UTC), time.Now().UTC(); !m.After(now); m = m.AddDate(0, 1, 0) {
		months.bounds = append(months.bounds, m)
	}
	months.bounds = append(months.bounds, months.bounds[len(months.bounds)-1].AddDate(0, 1, 0))
	bucket, args := months.dayBucket("l.created_at")
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT `+bucket+`, l.model_id, COUNT(*),
		       COALESCE(SUM(st.prompt_tokens), 0), COALESCE(SUM(st.completion_tokens), 0), COALESCE(SUM(st.cached_tokens), 0),
		       COALESCE(SUM(l.retail_charge_micro), 0), COALESCE(SUM(-l.delta_micro), 0)
		FROM commercial_ledger_entries l
		LEFT JOIN commercial_usage_settlements st ON st.usage_log_id = l.usage_log_id AND l.usage_log_id > 0
		WHERE l.user_id = ? AND l.entry_type = ?
		GROUP BY 1, 2 ORDER BY 1, 2`), append(args, userID, LedgerTypeUsage)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r UsageSummaryRow
		var month int
		if err := rows.Scan(&month, &r.ModelID, &r.Requests, &r.PromptTokens, &r.CompletionTokens, &r.CachedTokens,
			&r.RetailChargeMicro, &r.WalletDeductedMicro); err != nil {
			return nil, err
		}
		r.Month = months.bounds[month].Format("2006-01")
		out = append(out, r)
	}
	return out, rows.Err()
}

// ExportMyData answers the caller's data as a JSON download.
func (h *Handlers) ExportMyData(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok || u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized", "code": "unauthorized"})
		return
	}
	export, err := h.svc.ExportAccountData(c.Request.Context(), u.ID)
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="account-export-%d-%s.json"`, u.ID, export.ExportedAt.Format("20060102")))
	c.JSON(http.StatusOK, export)
}

// DeleteMyAccount deletes the caller's account; the client must drop its token afterwards.
func (h *Handlers) DeleteMyAccount(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok || u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized", "code": "unauthorized"})
		return
	}
	var req DeleteAccountInput
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_input"})
		return
	}
	forfeited, err := h.svc.DeleteAccount(c.Request.Context(), u.ID, req)
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "forfeited_micro": forfeited})
}
