// 职责: 实现后台可编辑的法律文档（服务条款、隐私政策、退款政策、可接受使用政策）：按版本存储与公开读取、管理员编辑记审计，以及注册时记录用户同意的条款版本。
// 关联文件:
//   internal/commercial/service_register.go
//   internal/commercial/handlers_accounts.go
//   internal/commercial/migrations.go
//   internal/commercial/service_audit.go
// 注意事项:
//   编辑只插入新版本、从不覆盖，用户同意过的版本始终可查；(slug, locale, version) 是主键，并发编辑时后到者得到 409。
//   种子文本照搬前端原有占位文字，并加「请由律师审阅后替换」提示；不要在种子里新增任何法律承诺。
//   正文是 Markdown，前端渲染时必须禁用原始 HTML。公开接口把 {{brand}}、{{email}} 换成品牌名与客服联系方式。

package commercial

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
)

const (
	LegalTerms         = "terms"
	LegalPrivacy       = "privacy"
	LegalRefund        = "refund"
	LegalAcceptableUse = "acceptable_use"

	legalTitleMax     = 200
	legalBodyMaxBytes = 1 << 20
)

var (
	legalSlugs   = []string{LegalTerms, LegalPrivacy, LegalRefund, LegalAcceptableUse}
	legalLocales = []string{"zh", "en"}
	// registrationLegalSlugs are the documents the sign-up page links to.
	registrationLegalSlugs = []string{LegalTerms, LegalPrivacy}

	ErrLegalOutdated    = errors.New("the terms or privacy policy changed while you were signing up, please review them again")
	ErrLegalDocConflict = errors.New("the document was changed at the same time by someone else, reload it and try again")
)

// LegalDoc is one version of a legal document in one locale.
type LegalDoc struct {
	Slug         string    `json:"slug"`
	Locale       string    `json:"locale"` // zh | en
	Version      int       `json:"version"`
	Title        string    `json:"title"`
	BodyMarkdown string    `json:"body_markdown"`
	UpdatedAt    time.Time `json:"updated_at"`
	UpdatedBy    int       `json:"updated_by,omitempty"` // editor user ID; 0 for the seed, left out of public answers
}

// LegalAcceptance records that a user accepted a document version, at sign-up.
type LegalAcceptance struct {
	Slug       string    `json:"slug"`
	Locale     string    `json:"locale"`
	Version    int       `json:"version"`
	AcceptedAt time.Time `json:"accepted_at"`
}

func migrateLegalDocs(ctx context.Context, tx *sql.Tx, d dialect) error {
	body := "TEXT"
	if d == "mysql" {
		body = "MEDIUMTEXT" // MySQL TEXT stops at 64 KiB
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_legal_docs (
			updated_at TIMESTAMP NOT NULL,
			slug %s NOT NULL,
			locale %s NOT NULL,
			version INTEGER NOT NULL,
			title %s NOT NULL,
			body_markdown %s NOT NULL,
			updated_by BIGINT NOT NULL,
			PRIMARY KEY (slug, locale, version)
		)`, d.varchar(32), d.varchar(8), d.varchar(255), body)); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, doc := range legalSeedDocs {
		var n int
		if err := tx.QueryRowContext(ctx, d.rebind(`SELECT COUNT(*) FROM commercial_legal_docs WHERE slug = ? AND locale = ?`),
			doc.Slug, doc.Locale).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, d.rebind(`INSERT INTO commercial_legal_docs
			(updated_at, slug, locale, version, title, body_markdown, updated_by) VALUES (?, ?, ?, 1, ?, ?, 0)`),
			now, doc.Slug, doc.Locale, doc.Title, doc.BodyMarkdown); err != nil {
			return err
		}
	}
	return nil
}

func migrateLegalAcceptances(ctx context.Context, tx *sql.Tx, d dialect) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_legal_acceptances (
			id %s,
			accepted_at TIMESTAMP NOT NULL,
			user_id BIGINT NOT NULL,
			slug %s NOT NULL,
			locale %s NOT NULL,
			version INTEGER NOT NULL
		)`, d.autoIncPK(), d.varchar(32), d.varchar(8))); err != nil {
		return err
	}
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_legal_acceptances_user", "commercial_legal_acceptances", "user_id", false)
}

const legalDocColumns = `slug, locale, version, title, body_markdown, updated_at, updated_by`

func (s *Store) queryLegalDocs(ctx context.Context, q string, args ...any) ([]LegalDoc, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LegalDoc{}
	for rows.Next() {
		var d LegalDoc
		if err := rows.Scan(&d.Slug, &d.Locale, &d.Version, &d.Title, &d.BodyMarkdown, &d.UpdatedAt, &d.UpdatedBy); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetLegalDoc returns the given version of a document, or the latest when version is 0.
func (s *Store) GetLegalDoc(ctx context.Context, slug, locale string, version int) (*LegalDoc, error) {
	q, args := `SELECT `+legalDocColumns+` FROM commercial_legal_docs WHERE slug = ? AND locale = ? `, []any{slug, locale}
	if version > 0 {
		q, args = q+`AND version = ?`, append(args, version)
	} else {
		q += `ORDER BY version DESC LIMIT 1`
	}
	docs, err := s.queryLegalDocs(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	if len(docs) == 0 {
		return nil, ErrNotFound
	}
	return &docs[0], nil
}

// ListLatestLegalDocs returns the latest version of every document and locale.
func (s *Store) ListLatestLegalDocs(ctx context.Context) ([]LegalDoc, error) {
	return s.queryLegalDocs(ctx, `SELECT `+legalDocColumns+` FROM commercial_legal_docs d
		WHERE version = (SELECT MAX(version) FROM commercial_legal_docs m WHERE m.slug = d.slug AND m.locale = d.locale)
		ORDER BY slug, locale`)
}

// InsertLegalDocVersion stores doc as the version after the latest one and returns it.
func (s *Store) InsertLegalDocVersion(ctx context.Context, doc LegalDoc) (*LegalDoc, error) {
	if err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COALESCE(MAX(version), 0) FROM commercial_legal_docs
		WHERE slug = ? AND locale = ?`), doc.Slug, doc.Locale).Scan(&doc.Version); err != nil {
		return nil, err
	}
	doc.Version++
	doc.UpdatedAt = time.Now().UTC()
	if _, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO commercial_legal_docs
		(updated_at, slug, locale, version, title, body_markdown, updated_by) VALUES (?, ?, ?, ?, ?, ?, ?)`),
		doc.UpdatedAt, doc.Slug, doc.Locale, doc.Version, doc.Title, doc.BodyMarkdown, doc.UpdatedBy); err != nil {
		// The primary key turns a concurrent edit that took this version number into an insert error.
		if latest, getErr := s.GetLegalDoc(ctx, doc.Slug, doc.Locale, 0); getErr == nil && latest.Version >= doc.Version {
			return nil, ErrLegalDocConflict
		}
		return nil, err
	}
	return &doc, nil
}

func (s *Store) InsertLegalAcceptances(ctx context.Context, userID int, locale string, versions map[string]int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	for _, slug := range slices.Sorted(maps.Keys(versions)) {
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO commercial_legal_acceptances
			(accepted_at, user_id, slug, locale, version) VALUES (?, ?, ?, ?, ?)`), now, userID, slug, locale, versions[slug]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListLegalAcceptances(ctx context.Context, userID int) ([]LegalAcceptance, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT slug, locale, version, accepted_at FROM commercial_legal_acceptances
		WHERE user_id = ? ORDER BY id`), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LegalAcceptance{}
	for rows.Next() {
		var a LegalAcceptance
		if err := rows.Scan(&a.Slug, &a.Locale, &a.Version, &a.AcceptedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetPublicLegalDoc returns a document version for display, with {{brand}} and {{email}} filled in.
func (s *Service) GetPublicLegalDoc(ctx context.Context, slug, locale string, version int) (*LegalDoc, error) {
	if !slices.Contains(legalSlugs, slug) {
		return nil, ErrNotFound
	}
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	doc, err := s.store.GetLegalDoc(ctx, slug, locale, version)
	if err != nil {
		return nil, err
	}
	brand := rs.BrandName
	if locale == "zh" {
		brand = cmp.Or(rs.BrandNameZh, brand)
	}
	contact := cmp.Or(rs.SupportEmail, rs.SupportURL, map[string]string{"zh": "平台客服", "en": "platform support"}[locale])
	doc.BodyMarkdown = strings.NewReplacer("{{brand}}", brand, "{{email}}", contact).Replace(doc.BodyMarkdown)
	doc.UpdatedBy = 0
	return doc, nil
}

// UpdateLegalDoc stores a new version of the document, unless title and body are unchanged.
func (s *Service) UpdateLegalDoc(ctx context.Context, slug, locale, title, body string) (*LegalDoc, error) {
	title = strings.TrimSpace(title)
	switch {
	case !slices.Contains(legalSlugs, slug):
		return nil, fmt.Errorf("%w: slug must be one of %s", ErrInvalidInput, strings.Join(legalSlugs, ", "))
	case !slices.Contains(legalLocales, locale):
		return nil, fmt.Errorf("%w: locale must be zh or en", ErrInvalidInput)
	case title == "" || utf8.RuneCountInString(title) > legalTitleMax:
		return nil, fmt.Errorf("%w: title is required and must be at most %d characters", ErrInvalidInput, legalTitleMax)
	case strings.TrimSpace(body) == "" || len(body) > legalBodyMaxBytes || !utf8.ValidString(body):
		return nil, fmt.Errorf("%w: body_markdown is required, UTF-8 and at most 1 MiB", ErrInvalidInput)
	}
	latest, err := s.store.GetLegalDoc(ctx, slug, locale, 0)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	// A new version would make sign-up forms that show the old one fail with legal_outdated.
	if latest != nil && latest.Title == title && latest.BodyMarkdown == body {
		return latest, nil
	}
	doc := LegalDoc{Slug: slug, Locale: locale, Title: title, BodyMarkdown: body}
	if u, ok := contexts.GetUser(ctx); ok && u != nil {
		doc.UpdatedBy = u.ID
	}
	saved, err := s.store.InsertLegalDocVersion(ctx, doc)
	if err != nil {
		return nil, err
	}
	s.Audit(ctx, "legal_doc.update", "legal_doc", slug+":"+locale, map[string]any{"version": saved.Version})
	return saved, nil
}

// currentRegistrationLegal returns the latest version of each sign-up document in locale. accepted holds
// the versions the sign-up form showed, if it sent them; any other version fails with ErrLegalOutdated.
func (s *Service) currentRegistrationLegal(ctx context.Context, locale string, accepted map[string]int) (map[string]int, error) {
	current := map[string]int{}
	for _, slug := range registrationLegalSlugs {
		doc, err := s.store.GetLegalDoc(ctx, slug, locale, 0)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		current[slug] = doc.Version
	}
	for slug, v := range accepted {
		if slices.Contains(registrationLegalSlugs, slug) && v != current[slug] {
			return nil, ErrLegalOutdated
		}
	}
	return current, nil
}

// recordRegistrationLegal stores the sign-up acceptances. The account already exists, so a failure
// only alerts: the versions can still be told from the sign-up time and the document history.
func (s *Service) recordRegistrationLegal(ctx context.Context, userID int, locale string, versions map[string]int) {
	if len(versions) == 0 {
		return
	}
	if err := s.store.InsertLegalAcceptances(ctx, userID, locale, versions); err != nil {
		log.Error(ctx, "record legal acceptance failed", log.Int("user_id", userID), log.Cause(err))
		s.Alerter().Notify(ctx, "legal_acceptance_failed", "register", map[string]any{"user_id": userID, "error": err.Error()})
	}
}

func (h *Handlers) GetPublicLegalDoc(c *gin.Context) {
	version := 0
	if raw := c.Query("version"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "version must be a positive integer", "code": "invalid_input"})
			return
		}
		version = v
	}
	doc, err := h.svc.GetPublicLegalDoc(c.Request.Context(), c.Param("slug"),
		mailLang(c.Query("locale"), c.GetHeader("Accept-Language")), version)
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, doc)
}

func (h *Handlers) AdminListLegalDocs(c *gin.Context) {
	docs, err := h.svc.Store().ListLatestLegalDocs(c.Request.Context())
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": docs})
}

func (h *Handlers) AdminUpdateLegalDoc(c *gin.Context) {
	var req struct {
		Title        string `json:"title"`
		BodyMarkdown string `json:"body_markdown"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_input"})
		return
	}
	doc, err := h.svc.UpdateLegalDoc(c.Request.Context(), c.Param("slug"), c.Param("locale"), req.Title, req.BodyMarkdown)
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, doc)
}

// legalSeedDocs is version 1 of each document: the placeholder text the frontend showed before the documents
// became editable, under a notice to have a lawyer replace it. Do not add commitments here.
var legalSeedDocs = []LegalDoc{
	{Slug: LegalTerms, Locale: "zh", Title: "服务条款", BodyMarkdown: `> **提示：本文为占位文本，请由律师审阅后替换。**

适用于 {{brand}} 提供的全部 API 路由网关、控制台及商业化计费服务。

## 1. 服务范围与密钥保管

{{brand}} 提供兼容 OpenAI、Anthropic、Gemini 等协议的统一大模型路由网关服务。您应妥善保管账户密码与 API Key，并对其名下产生的所有调用与费用承担责任。

## 2. 计量计费、钱包余额与订阅套餐

API 调用按实时公开单价与实际 Token 消耗结算（按次计费端点按配置的按次价格结算；未能即时取得实际用量的请求可能先按估算暂记并在对账后多退少补）。在适用模型范围内优先扣减生效套餐额度，超出部分自动从预充值钱包余额扣减。预充值余额与有效周期遵循平台退款政策。

## 3. 合理使用与风控规范

严禁恶意刷注册、共享账号倒卖、尝试绕过限流或余额风控、或通过本网关传输违法违规内容。{{brand}} 有权对异常或滥用账号采取限流或封禁措施。

## 4. 可用性说明与技术支持

{{brand}} 内置自适应延迟评分与多渠道自动故障切换机制，但上游模型厂商自身服务中断不在直接可控范围内。如需账务或技术支持，请联系 {{email}}。
`},
	{Slug: LegalTerms, Locale: "en", Title: "Terms of Service", BodyMarkdown: `> **Notice: this is placeholder text. Have a lawyer review and replace it (请由律师审阅后替换).**

Applies to all API, Console, and Billing services operated under {{brand}}.

## 1. Service Scope & API Access

{{brand}} provides a unified commercial AI API routing gateway supporting OpenAI, Anthropic, Gemini, and compatible protocols. You are responsible for safeguarding your API keys and all traffic billed under your account.

## 2. Billing, Credits & Subscriptions

API requests are metered by actual token usage at published retail pricing (per-call endpoints are billed at configured per-call prices; requests without an immediate usage report may be held as an estimated charge and reconciled once settled). Subscription plan quotas are applied first within eligible model scopes, with overflow billed to your prepaid wallet balance. Prepaid credits and active periods follow the platform refund policy.

## 3. Acceptable Use & Fair Limits

Automated abuse, credential sharing, bypassing rate or balance controls, or routing prohibited content is strictly forbidden. {{brand}} may throttle or suspend accounts engaged in abusive behavior to protect platform reliability.

## 4. Availability & Support

While {{brand}} employs adaptive latency routing and automatic failover across upstream providers, upstream provider outages remain outside our direct control. For billing or technical inquiries, contact {{email}}.
`},
	{Slug: LegalPrivacy, Locale: "zh", Title: "隐私政策", BodyMarkdown: `> **提示：本文为占位文本，请由律师审阅后替换。**

适用于 {{brand}} 提供的全部 API 路由网关、控制台及商业化计费服务。

## 1. 账户与账务信息收集

{{brand}} 会收集您的注册邮箱、姓名、钱包账本、订单记录、API Key 标识、访问 IP 与 User-Agent、条款同意记录、两步验证或 OIDC 绑定信息，以及在开启审核或正文存储时产生的相关记录，用于身份认证、计费结算、安全防护与合规审计。

## 2. 调用日志与元数据

网关会记录请求模型、Token 数量、耗时与结算金额用于用量统计与对账。请求体内容留存策略遵循平台管理员配置的数据存储与清理周期。

## 3. 第三方支付安全

充值支付由您选择的第三方支付网关（支付宝、微信支付、Stripe、NOWPayments 或易支付）独立完成，{{brand}} 不存储任何银行卡号或支付密码。

## 4. 数据安全与删除申请

系统对用户密码采用强哈希存储，并在配置主密钥时对支付密钥等敏感设置进行加密与脱敏保护。您可以在控制台「账户与安全」中自助导出数据或注销账号；如需协助或注销前退款，请联系 {{email}}。
`},
	{Slug: LegalPrivacy, Locale: "en", Title: "Privacy Policy", BodyMarkdown: `> **Notice: this is placeholder text. Have a lawyer review and replace it (请由律师审阅后替换).**

Applies to all API, Console, and Billing services operated under {{brand}}.

## 1. Account & Billing Data

{{brand}} collects your email address, profile name, wallet ledger, order metadata, API key identifiers, client IP and user agent, legal acceptance records, two-factor/OIDC bindings, and (when enabled) moderation hits and request/response bodies to authenticate access, settle usage, maintain security, and satisfy audit requirements.

## 2. API Request Metadata

Gateway logs record model IDs, token counts, latency, and settlement amounts for usage analytics and reconciliation. Request payload storage is controlled by the platform administrator's data retention policy.

## 3. Payment Processing

Checkout transactions are processed through configured third-party gateways (Alipay, WeChat Pay, Stripe, NOWPayments, or EasyPay). {{brand}} never stores raw bank card numbers or payment passwords.

## 4. Security & Data Inquiries

All passwords are stored as strong hashes, and gateway secrets are masked and encrypted at rest when a secret key is configured. You can export your data or delete your account from the Account & security page; for assistance or pre-deletion refunds, contact {{email}}.
`},
	{Slug: LegalRefund, Locale: "zh", Title: "退款政策", BodyMarkdown: `> **提示：本文为占位文本，请由律师审阅后替换。**

本文档尚未填写。
`},
	{Slug: LegalRefund, Locale: "en", Title: "Refund Policy", BodyMarkdown: `> **Notice: this is placeholder text. Have a lawyer review and replace it (请由律师审阅后替换).**

This document has not been written yet.
`},
	{Slug: LegalAcceptableUse, Locale: "zh", Title: "可接受使用政策", BodyMarkdown: `> **提示：本文为占位文本，请由律师审阅后替换。**

适用于 {{brand}} 提供的全部 API 路由网关、控制台及商业化计费服务。

## 合理使用与风控规范

严禁恶意刷注册、共享账号倒卖、尝试绕过限流或余额风控、或通过本网关传输违法违规内容。{{brand}} 有权对异常或滥用账号采取限流或封禁措施。
`},
	{Slug: LegalAcceptableUse, Locale: "en", Title: "Acceptable Use Policy", BodyMarkdown: `> **Notice: this is placeholder text. Have a lawyer review and replace it (请由律师审阅后替换).**

Applies to all API, Console, and Billing services operated under {{brand}}.

## Acceptable Use & Fair Limits

Automated abuse, credential sharing, bypassing rate or balance controls, or routing prohibited content is strictly forbidden. {{brand}} may throttle or suspend accounts engaged in abusive behavior to protect platform reliability.
`},
}
