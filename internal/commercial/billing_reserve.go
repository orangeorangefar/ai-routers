// 职责: 准入预扣估算：读出请求的模型、请求体大小与输出上限，按模型各路由的价格估算这次请求最多花多少钱。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/pricing.go
//   internal/commercial/reservation.go
//   internal/server/biz/cost_calc.go
// 注意事项:
//   预扣 = (请求体字节/3 个输入 token × 输入单价 + 输出上限 × n × 输出单价) × 零售倍率，按 biz.ComputeUsageCost 计价，
//   取各路由的最高值，且不低于 computeReserveMicro 给出的下限（$0.01 起，按端点和请求体大小放大）。
//   请求体只在这里读一次（最多读到入站处理器的上限 64MB，余下的留给处理器拒绝），读完放回，下游照常读取；
//   内容审核复用这里读出的字节，不再自己读。multipart 只读 model 和 n 两个表单字段，JSON 以外的请求体不解析。

package commercial

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

const (
	defaultMaxOutputTokens       = 4096
	defaultMaxInflight           = 8
	defaultMaxChargePerCallMicro = 50_000_000 // $50 safe default cap per single request; 0 disables
	// Caps on what a request can claim, so a huge max_tokens or n cannot overflow the estimate.
	maxEstimatedOutputTokens = 1 << 20
	maxEstimatedChoices      = 128
)

func (rs *RuntimeSettings) maxChargePerCallMicro() int64 {
	if rs == nil || rs.MaxChargePerCallMicro == nil {
		return defaultMaxChargePerCallMicro
	}
	if *rs.MaxChargePerCallMicro <= 0 {
		return 0
	}
	return *rs.MaxChargePerCallMicro
}

func (rs *RuntimeSettings) maxOutputTokensOrDefault() int64 {
	if rs.DefaultMaxOutputTokens > 0 {
		return min(rs.DefaultMaxOutputTokens, maxEstimatedOutputTokens)
	}
	return defaultMaxOutputTokens
}

func (rs *RuntimeSettings) maxInflightOrDefault() int {
	if rs.MaxInflightPerUser > 0 {
		return rs.MaxInflightPerUser
	}
	return defaultMaxInflight
}

// ErrModelNotPriced means some route of the requested model has neither a channel nor a model library price.
var ErrModelNotPriced = errors.New("model has no price")

// billingRequest is what admission prices a request by.
type billingRequest struct {
	model     string
	bodyBytes int64
	maxOutput int64 // output cap per choice the request sets; 0: not set
	choices   int64 // completions requested (n); 0: not set
}

// maxInboundBody is the most the inbound handlers read of a request body (llm/httpclient.ReadHTTPRequest); they
// refuse a longer one.
const maxInboundBody = 64 << 20

// decodeInboundBody decompresses raw according to req's Content-Encoding using the same 64MB-bounded
// reader as the inbound API handlers. Requests without Content-Encoding are returned unchanged.
func decodeInboundBody(req *http.Request, raw []byte) ([]byte, error) {
	if len(raw) == 0 || req.Header.Get("Content-Encoding") == "" {
		return raw, nil
	}
	decoded, err := httpclient.ReadHTTPRequest(&http.Request{
		Method: req.Method, URL: req.URL, Header: req.Header.Clone(), Body: io.NopCloser(bytes.NewReader(raw)),
	})
	if err != nil {
		return nil, err
	}
	return decoded.Body, nil
}

// inspectBillingRequest reads the requested model, the body size and the output cap. It reads the body, whole up to
// maxInboundBody, puts the raw bytes back for the handlers and returns the decoded bytes, which moderation reuses.
func inspectBillingRequest(c *gin.Context) (billingRequest, []byte, error) {
	r := c.Request
	req := billingRequest{model: requestedModelFromURL(c), bodyBytes: max(r.ContentLength, 0)}
	if r.Body == nil || r.Body == http.NoBody {
		return req, nil, nil
	}
	orig := r.Body
	raw, err := io.ReadAll(io.LimitReader(orig, maxInboundBody+1))
	if err != nil {
		return req, nil, err
	}
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), orig)) // past the limit, the rest is for the handler to refuse
	if len(raw) > maxInboundBody {
		req.bodyBytes = int64(len(raw))
		return req, raw, nil
	}
	body, err := decodeInboundBody(r, raw)
	if err != nil {
		return req, nil, err
	}
	req.bodyBytes = int64(len(body))
	rawCT := r.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(rawCT)
	ct := strings.ToLower(mediaType)
	if ct == "" {
		ct = strings.ToLower(rawCT)
	}
	if ct == "multipart/form-data" || strings.HasPrefix(ct, "multipart/form-data") {
		model, n := multipartFields(body, rawCT)
		if req.model == "" {
			req.model = model
		}
		req.choices = n
		return req, body, nil
	}
	if ct != "" && !strings.Contains(ct, "json") {
		return req, body, nil
	}
	if req.model == "" {
		req.model = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	}
	req.maxOutput = maxIntField(body, maxEstimatedOutputTokens, "max_tokens", "max_completion_tokens", "max_output_tokens", "generationConfig.maxOutputTokens")
	req.choices = maxIntField(body, maxEstimatedChoices, "n", "generationConfig.candidateCount")
	return req, body, nil
}

// multipartFields reads the model and n form fields of a multipart body (audio transcription, image edits,
// videos); file parts are skipped.
func multipartFields(body []byte, contentType string) (model string, n int64) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || params["boundary"] == "" {
		return "", 0
	}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		part, err := mr.NextPart()
		if err != nil {
			return model, n
		}
		if part.FileName() != "" {
			continue
		}
		v, _ := io.ReadAll(io.LimitReader(part, 1024))
		switch part.FormName() {
		case "model":
			model = strings.TrimSpace(string(v))
		case "n":
			if f, err := strconv.ParseFloat(strings.TrimSpace(string(v)), 64); err == nil && f > 0 {
				n = int64(min(f, maxEstimatedChoices))
			}
		}
	}
}

// maxIntField returns the largest of the numeric JSON fields at paths, clamped to [0, ceiling].
func maxIntField(body []byte, ceiling float64, paths ...string) int64 {
	var v float64
	for _, f := range gjson.GetManyBytes(body, paths...) {
		v = max(v, f.Float())
	}
	return int64(min(v, ceiling))
}

// requestedModelFromURL returns the model named by ?model= (Realtime) or a Gemini path /models/<model>:<action>.
func requestedModelFromURL(c *gin.Context) string {
	if m := strings.TrimSpace(c.Query("model")); m != "" {
		return m
	}
	p := c.Request.URL.Path
	_, rest, ok := strings.Cut(p, "/models/")
	if !ok {
		return ""
	}
	if colon := strings.IndexByte(rest, ':'); colon > 0 {
		return strings.TrimSpace(rest[:colon])
	}
	if slash := strings.IndexByte(rest, '/'); slash > 0 {
		return strings.TrimSpace(rest[:slash])
	}
	return strings.TrimSpace(rest)
}

// promptTokens estimates the request's input tokens from its body size.
func (req billingRequest) promptTokens() int64 { return req.bodyBytes / 3 }

// outputCap is the most output tokens the request can ask for: its max tokens, or the default, times n.
func (req billingRequest) outputCap(rs *RuntimeSettings) int64 {
	perChoice := req.maxOutput
	if perChoice <= 0 {
		perChoice = rs.maxOutputTokensOrDefault()
	}
	return perChoice * max(req.choices, 1)
}

// quoteReserveMicro estimates the most req can cost in retail micro-USD.
func (s *Service) quoteReserveMicro(ctx context.Context, req billingRequest, systemCurrency string, rs *RuntimeSettings) (int64, error) {
	return s.quoteTokensMicro(ctx, req.model, req.promptTokens(), req.outputCap(rs), systemCurrency, rs)
}

// quoteTokensMicro prices prompt and completion tokens of model in retail micro-USD like settlement does, on each
// route the model can take, the dearest route counting. It is 0 when the model is unknown or no channel serves it.
// A route without a price fails with ErrModelNotPriced unless allow_unpriced_models, which quotes the fallback rate.
func (s *Service) quoteTokensMicro(ctx context.Context, model string, prompt, completion int64, systemCurrency string, rs *RuntimeSettings) (int64, error) {
	routes, err := s.routePrices(ctx, model)
	if err != nil || len(routes) == 0 {
		return 0, err
	}
	usage := &llm.Usage{PromptTokens: prompt, CompletionTokens: completion}
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	now := time.Now()
	var quote int64
	for _, r := range routes {
		if r.price == nil {
			if !rs.AllowUnpricedModels {
				return 0, ErrModelNotPriced
			}
			quote = max(quote, fallbackRetailMicro(usage.TotalTokens, rs.FallbackPer1KMicroUSD))
			continue
		}
		_, cost := biz.ComputeUsageCost(usage, *r.price, now)
		upstream, err := costMicroUSD(cost.InexactFloat64(), routeCurrency(r, systemCurrency), rs.CNYPerUSD)
		if err != nil {
			return 0, err
		}
		quote = max(quote, ApplyMultiplier(upstream, sellMultiplier(rs)))
	}
	return quote, nil
}
