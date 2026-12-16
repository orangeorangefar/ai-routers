// 职责: 关键词内容审核：转发上游前检查请求里的用户输入文本，命中后按设置拦截（400 content_blocked，不预扣、不扣费）或只记录；记录只存命中的规则、用户和请求 ID，不存原文。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/billing_reserve.go
//   internal/commercial/service_settings.go
//   internal/commercial/service_accounts.go
//   llm/httpclient/utils.go
// 注意事项:
//   挂在 BillingMiddleware 识别出租户之后、RPM 计数与预扣之前，被拦截的请求不计数也不预扣：
//   enforce_billing=false、noauth Key、commercial.enabled=false 时不审核，系统 Owner 豁免。
//   请求体由准入的 inspectBillingRequest 读出（billing_reserve.go），审核复用那份字节，不再自己读 body。
//   WebSocket / Realtime 连接建立后的消息不经过这里。
//   只看顶层文本字段（moderatedFields，键名按 encoding/json 的规则不区分大小写，重复的键都看），收集其中全部字符串，跳过 data: URI 和长 base64。
//   请求体按 Content-Encoding 解压后再看；解不开、超过 64MB 或 JSON 不合法时，入站处理器本来就会拒绝，这里不拦（JSON 不合法时退回整段原文匹配）。
//   关键词按小写子串匹配，re: 开头的行按 Go 正则匹配原文（忽略大小写请写 (?i)）；编码、拆字、谐音、图片里的文字之类的绕过挡不住。
//   编译好的规则按设置原文缓存，设置变化后的第一个请求重建。
//   被拦截的请求不计 RPM、也不要求余额，所以命中记录按用户限量（每分钟 moderationHitsPerMinute 条），超出的照样拦截、不再写库。

package commercial

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
)

const (
	ModerationActionBlock = "block"
	ModerationActionLog   = "log"

	moderationRegexPrefix = "re:"
	moderationMaxRules    = 1000
	// The list lives in the settings JSON, which MySQL stores in a 64KB TEXT column.
	moderationMaxListBytes = 16 * 1024
)

// moderatedFields are the top-level request fields that carry prompt text in the OpenAI, Anthropic, Gemini,
// Jina, Doubao, rerank and decisions formats.
var moderatedFields = []string{
	"messages", "prompt", "negative_prompt", "input", "instructions", "system", "contents", "systemInstruction",
	"system_instruction", "query", "documents", "content", "text", "questions",
}

// ModerationHit records that a request matched a moderation rule. It never holds the request text.
type ModerationHit struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	UserID    int       `json:"user_id"`
	UserEmail string    `json:"user_email,omitempty"`
	RequestID string    `json:"request_id"` // the AH-Request-Id response header
	Rule      string    `json:"rule"`
	Action    string    `json:"action"`
}

type moderationRule struct {
	line    string // as configured, recorded on a hit
	keyword string // lowercased; empty for a pattern
	pattern *regexp.Regexp
}

type moderationRuleSet struct {
	source string
	rules  []moderationRule
}

// compileModerationRules parses moderation_keywords: one rule per line, blank lines ignored. It returns
// every valid rule, and an error naming the first invalid line.
func compileModerationRules(source string) (*moderationRuleSet, error) {
	set := &moderationRuleSet{source: source}
	var firstErr error
	for i, line := range strings.Split(source, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		rule := moderationRule{line: line}
		if expr, ok := strings.CutPrefix(line, moderationRegexPrefix); ok {
			var err error
			if expr = strings.TrimSpace(expr); expr == "" {
				err = errors.New("empty regular expression")
			} else if rule.pattern, err = regexp.Compile(expr); err == nil && rule.pattern.MatchString("") {
				err = errors.New("the expression matches empty text, so it would match every request")
			}
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("moderation_keywords line %d: %w", i+1, err)
				}
				continue
			}
		} else {
			rule.keyword = strings.ToLower(line)
		}
		set.rules = append(set.rules, rule)
	}
	return set, firstErr
}

// normalizeModerationSettings trims the rule list and rejects an unknown action or an invalid rule.
func normalizeModerationSettings(rs *RuntimeSettings) error {
	switch rs.ModerationAction = strings.ToLower(strings.TrimSpace(rs.ModerationAction)); rs.ModerationAction {
	case "", ModerationActionBlock, ModerationActionLog: // "" is block
	default:
		return errors.New("moderation_action must be block or log")
	}
	lines := []string{}
	for line := range strings.SplitSeq(rs.ModerationKeywords, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	rs.ModerationKeywords = strings.Join(lines, "\n")
	if len(lines) > moderationMaxRules || len(rs.ModerationKeywords) > moderationMaxListBytes {
		return fmt.Errorf("moderation_keywords is limited to %d rules and %d KB", moderationMaxRules, moderationMaxListBytes/1024)
	}
	set, err := compileModerationRules(rs.ModerationKeywords)
	if err != nil {
		return err
	}
	if rs.ModerationEnabled && len(set.rules) == 0 {
		return errors.New("moderation_enabled needs at least one rule in moderation_keywords")
	}
	return nil
}

// match returns the first rule that matches text.
// ponytail: one pass over the text per rule, O(len(text) × rules); move keywords to an Aho-Corasick automaton
// if long lists on long prompts show up in request latency.
func (set *moderationRuleSet) match(text string) (string, bool) {
	lower := strings.ToLower(text)
	for _, r := range set.rules {
		if r.pattern != nil && r.pattern.MatchString(text) || r.pattern == nil && strings.Contains(lower, r.keyword) {
			return r.line, true
		}
	}
	return "", false
}

// moderationRules returns the compiled rules of source, rebuilding them when the settings changed.
func (s *Service) moderationRules(ctx context.Context, source string) *moderationRuleSet {
	if set := s.acct.moderation.Load(); set != nil && set.source == source {
		return set
	}
	set, err := compileModerationRules(source)
	if err != nil {
		log.Warn(ctx, "moderation rules contain an invalid line; it is ignored", log.Cause(err))
	}
	s.acct.moderation.Store(set)
	return set
}

// moderateRequest checks the prompt text in body, the request body of userID as billing admission read it. It
// returns true when it blocked the request and answered it; in log mode it only records the hit.
func (s *Service) moderateRequest(c *gin.Context, rs *RuntimeSettings, userID int, isOwner bool, body []byte) bool {
	if !rs.ModerationEnabled || isOwner {
		return false
	}
	ctx := c.Request.Context()
	set := s.moderationRules(ctx, rs.ModerationKeywords)
	if len(set.rules) == 0 {
		return false
	}
	text := moderationTextDecoded(c.Request.Header.Get("Content-Type"), body)
	if text == "" {
		return false
	}
	rule, hit := set.match(text)
	if !hit {
		return false
	}
	action := ModerationActionBlock
	if rs.ModerationAction == ModerationActionLog {
		action = ModerationActionLog
	}
	requestID, _ := contexts.GetRequestID(ctx)
	s.recordModerationHit(ctx, ModerationHit{UserID: userID, RequestID: requestID, Rule: rule, Action: action})
	if action == ModerationActionLog {
		return false
	}
	c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": gin.H{
		"type":    "invalid_request_error",
		"code":    "content_blocked",
		"message": "The request was blocked by the content policy of this service.",
	}})
	return true
}

// moderationHitsPerMinute caps the hits one user files a minute: blocked requests use no rate budget or balance.
const moderationHitsPerMinute = 30

func (s *Service) recordModerationHit(ctx context.Context, hit ModerationHit) {
	if ok, _, err := s.rateLimiter.Allow(ctx, "moderation_hit:"+strconv.Itoa(hit.UserID), moderationHitsPerMinute, time.Minute); !ok && err == nil {
		return
	}
	hit.CreatedAt = time.Now().UTC()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := s.store.InsertModerationHit(sctx, hit); err != nil {
		log.Error(ctx, "failed to record a moderation hit", log.Int("user_id", hit.UserID), log.Cause(err))
	}
	s.Alerter().Notify(ctx, "moderation_hit", hit.Action, map[string]any{"rule": hit.Rule, "user_id": hit.UserID, "request_id": hit.RequestID})
}

// moderationText returns the prompt text of raw, the body of req, one string per line.
func moderationText(req *http.Request, raw []byte) string {
	if len(raw) == 0 || len(raw) > maxInboundBody {
		return ""
	}
	decoded, err := decodeInboundBody(req, raw)
	if err != nil {
		return ""
	}
	return moderationTextDecoded(req.Header.Get("Content-Type"), decoded)
}

func moderationTextDecoded(contentType string, decoded []byte) string {
	if len(decoded) == 0 || len(decoded) > maxInboundBody {
		return ""
	}
	if mediaType, params, err := mime.ParseMediaType(contentType); err == nil && strings.HasPrefix(mediaType, "multipart/") {
		return multipartModerationText(decoded, params["boundary"])
	}
	return jsonModerationText(decoded)
}

func isModeratedField(name string) bool {
	for _, f := range moderatedFields {
		if strings.EqualFold(name, f) { // encoding/json matches keys the same way
			return true
		}
	}
	return false
}

// jsonModerationText collects the strings under the moderated top-level fields of a JSON object, in one pass.
func jsonModerationText(body []byte) string {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	type frame struct{ object, wantKey bool }
	var (
		sb         strings.Builder
		stack      []frame
		collecting bool
	)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return sb.String()
		}
		if err != nil {
			return string(body) // not JSON: match the raw body rather than nothing
		}
		top := len(stack) - 1
		switch v := tok.(type) {
		case json.Delim:
			if v == '{' || v == '[' {
				stack = append(stack, frame{object: v == '{', wantKey: v == '{'})
				continue
			}
			stack = stack[:top]
		case string:
			if top >= 0 && stack[top].wantKey {
				stack[top].wantKey = false
				if top == 0 {
					collecting = isModeratedField(v)
				}
				continue
			}
			if collecting && !looksLikeBinary(v) {
				sb.WriteString(v)
				sb.WriteByte('\n')
			}
		}
		// A value ended, so the enclosing object expects a key next.
		if top = len(stack) - 1; top >= 0 && stack[top].object {
			stack[top].wantKey = true
		}
	}
}

// multipartModerationText collects the moderated non-file fields of a multipart body.
func multipartModerationText(body []byte, boundary string) string {
	var sb strings.Builder
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		part, err := reader.NextPart()
		if err != nil {
			return sb.String()
		}
		if part.FileName() == "" && isModeratedField(part.FormName()) {
			value, _ := io.ReadAll(part)
			sb.Write(value)
			sb.WriteByte('\n')
		}
	}
}

// looksLikeBinary reports data: URIs and long base64 strings (images, audio, encrypted reasoning).
func looksLikeBinary(s string) bool {
	if strings.HasPrefix(s, "data:") {
		return strings.Contains(s[:min(len(s), 128)], ";base64,")
	}
	if len(s) < 512 {
		return false
	}
	for i := range len(s) {
		if !isBase64Byte(s[i]) {
			return false
		}
	}
	return true
}

func isBase64Byte(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
		c == '+' || c == '/' || c == '=' || c == '-' || c == '_' || c == '\n' || c == '\r'
}

func migrateModerationHits(ctx context.Context, tx *sql.Tx, d dialect) error {
	_, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_moderation_hits (
			id %s,
			created_at TIMESTAMP NOT NULL,
			user_id BIGINT NOT NULL,
			request_id %s NOT NULL DEFAULT '',
			rule TEXT NOT NULL,
			action %s NOT NULL
		)`, d.autoIncPK(), d.varchar(64), d.varchar(16)))
	return err
}

const defaultModerationHitRetentionDays = 180

func (rs *RuntimeSettings) moderationHitRetentionDays() int {
	if rs == nil || rs.ModerationHitRetentionDays == nil {
		return defaultModerationHitRetentionDays
	}
	if *rs.ModerationHitRetentionDays <= 0 {
		return 0
	}
	return *rs.ModerationHitRetentionDays
}

func migrateModerationHitsCreatedIndex(ctx context.Context, tx *sql.Tx, d dialect) error {
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_moderation_hits_created", "commercial_moderation_hits", "created_at", false)
}

const (
	moderationPruneBatch      = 2000
	moderationPruneMaxBatches = 50
)

// PruneModerationHits deletes moderation hit rows strictly older than cutoff (UTC) in bounded batches.
func (s *Store) PruneModerationHits(ctx context.Context, cutoff time.Time) (int64, error) {
	cutoff = cutoff.UTC()
	var total int64
	// Double subquery keeps MySQL 8 happy when deleting from the table referenced in the IN clause.
	q := s.rebind(`
		DELETE FROM commercial_moderation_hits
		WHERE id IN (
			SELECT id FROM (
				SELECT id FROM commercial_moderation_hits WHERE created_at < ? ORDER BY id LIMIT ?
			) AS batch
		)`)
	for range moderationPruneMaxBatches {
		res, err := s.db.ExecContext(ctx, q, cutoff, moderationPruneBatch)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < moderationPruneBatch {
			break
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
	return total, nil
}

func (s *Store) InsertModerationHit(ctx context.Context, h ModerationHit) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO commercial_moderation_hits (created_at, user_id, request_id, rule, action)
		VALUES (?, ?, ?, ?, ?)`), h.CreatedAt, h.UserID, h.RequestID, h.Rule, h.Action)
	return err
}

// ListModerationHits returns hits newest first.
func (s *Store) ListModerationHits(ctx context.Context, limit, offset int) ([]ModerationHit, int64, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM commercial_moderation_hits`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT id, created_at, user_id, request_id, rule, action
		FROM commercial_moderation_hits ORDER BY id DESC LIMIT ? OFFSET ?`), limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []ModerationHit{}
	for rows.Next() {
		var h ModerationHit
		if err := rows.Scan(&h.ID, &h.CreatedAt, &h.UserID, &h.RequestID, &h.Rule, &h.Action); err != nil {
			return nil, 0, err
		}
		out = append(out, h)
	}
	return out, total, rows.Err()
}

// AdminListModerationHits lists moderation hits with the users' emails.
func (h *Handlers) AdminListModerationHits(c *gin.Context) {
	limit, offset := parsePage(c)
	ctx := c.Request.Context()
	items, total, err := h.svc.store.ListModerationHits(ctx, limit, offset)
	if err != nil {
		writeAccountError(c, err)
		return
	}
	ids := make([]int, len(items))
	for i := range items {
		ids[i] = items[i].UserID
	}
	emails := h.svc.lookupEmails(ctx, ids)
	for i := range items {
		items[i].UserEmail = emails[items[i].UserID]
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}
