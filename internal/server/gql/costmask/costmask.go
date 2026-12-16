// 职责: GraphQL 字段中间件，调用方不应看到上游成本和上游交互细节时，把成本字段和执行记录里发往上游的请求头、请求体、URL、模型名及上游原始响应改写为 null（可空字段）或零值（非空字段），并拒绝能反推隐藏数据的 where 过滤条件。
// 关联文件:
//   internal/server/gql/graphql.go
//   internal/server/gql/openapi/graphql.go
//   internal/commercial/cost_visibility.go
// 注意事项:
//   只有商业模块提供 hide 函数时才挂载；商业关闭时 hide 为 nil，两个 GraphQL 端点的行为与上游完全一致。
//   非空字段不能返回 nil：gqlgen 会报 "must not be null" 并把父对象一起置空，所以返回同类型零值；非空 JSON 字段返回 {}。
//   执行记录落库时只按固定名单脱敏请求头，渠道覆盖头（如 Helicone-Auth）是明文，所以整段遮住，而不是只遮已知的鉴权头。
//   新增成本字段时要加进 Fields，可过滤的成本字段还要让 probes 认得，并同步更新对外接口说明。
//   ent 的 hasXWith 过滤是普通 SQL 子查询，不经过被连实体的隐私策略，只看返回条数就能逐位试出值，所以只能在入参上拦。

// Package costmask hides upstream cost fields from callers that are not system viewers.
package costmask

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/99designs/gqlgen/graphql"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/privacy"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
)

// Fields lists the upstream cost and upstream exchange fields per GraphQL object type, across the admin and
// OpenAPI schemas.
var Fields = map[string][]string{
	// What the gateway sent upstream (channel header and body overrides, URL, mapped model) and what came back.
	"RequestExecution":       {"modelID", "upstreamModelID", "requestHeaders", "requestURL", "requestBody", "responseHeaders", "responseBody", "responseChunks"},
	"Request":                {"responseHeaders"}, // the last execution's upstream response headers
	"UsageLog":               {"totalCost", "costItems", "costPriceReferenceID"},
	"UsageStatsByUser":       {"totalCost"},
	"APIKeyQuotaUsage":       {"totalCost"},
	"UsageMetadata":          {"totalCost"},
	"DailyRequestStats":      {"cost"},
	"CostStatsByChannel":     {"cost"},
	"CostStatsByModel":       {"cost"},
	"CostStatsByAPIKey":      {"cost"},
	"AnalyticsOverview":      {"totalCost"},
	"AnalyticsDailyStat":     {"cost"},
	"AnalyticsDimensionStat": {"cost"},
}

// ErrHiddenFilter rejects a filter whose row count would reveal data the caller is not shown.
var ErrHiddenFilter = fmt.Errorf("%w: filters on upstream cost, upstream request details, channels, data storages or members' other memberships need system read access", privacy.Deny)

var (
	errorURLPattern     = regexp.MustCompile(`(?i)\b(?:https?|wss?|socks5h?|grpcs?|unix)://[^\s"'` + "`" + `<>]+`)
	errorNetAddrPattern = regexp.MustCompile(`(?i)\b((?:dial|read|write|connect)\s+(?:tcp|udp)[46]?|lookup)\s+(?:\[[0-9a-f:.%_a-z0-9-]+\]|[^\s:;,)>]+)(?::\d+)?(?:->(?:\[[0-9a-f:.%_a-z0-9-]+\]|[^\s:;,)>]+)(?::\d+)?)?(?:\s+on\s+(?:\[[0-9a-f:.%_a-z0-9-]+\]|[^\s:;,)>]+)(?::\d+)?)?`)
)

// SanitizeErrorMessage removes upstream URLs, query parameters and dial/DNS targets from an error
// message before exposing it to a tenant that cannot read upstream channel details.
func SanitizeErrorMessage(msg string) string {
	out := errorURLPattern.ReplaceAllString(msg, "[redacted-url]")
	out = errorNetAddrPattern.ReplaceAllString(out, "$1 [redacted-host]")
	return out
}

// hasSystemScope checks a site-wide grant, ignoring project-level memberships so a project owner
// cannot satisfy cross-tenant filter checks (such as ScopeReadUsers) with a project-scoped role.
func hasSystemScope(ctx context.Context, required scopes.ScopeSlug) bool {
	p, ok := authz.GetPrincipal(ctx)
	if !ok {
		return false
	}
	switch p.Type {
	case authz.PrincipalTypeSystem, authz.PrincipalTypeTest:
		return true
	case authz.PrincipalTypeUser:
		return scopes.UserHasScope(ctx, required)
	case authz.PrincipalTypePlugin:
		if p.UserID == nil {
			return authz.HasScope(ctx, required)
		}
		return scopes.UserHasScope(ctx, required)
	case authz.PrincipalTypeAPIKey:
		key, ok := contexts.GetAPIKey(ctx)
		return ok && key != nil && key.Type == apikey.TypeServiceAccount && slices.Contains(key.Scopes, string(required))
	default:
		return false
	}
}

// FilterProbeMiddleware blocks cross-tenant hasXWith filters (channels, data storages, and other users'
// memberships/keys/roles) unconditionally, even when commercial mode is disabled, unless the caller holds
// the matching system-level read scope.
func FilterProbeMiddleware() graphql.FieldMiddleware {
	return func(ctx context.Context, next graphql.Resolver) (any, error) {
		if fc := graphql.GetFieldContext(ctx); fc != nil && len(fc.Args) > 0 {
			var found crossTenantProbes
			scanCrossTenant(reflect.ValueOf(fc.Args), &found, false)
			if (found.channel && !hasSystemScope(ctx, scopes.ScopeReadChannels)) ||
				(found.dataStorage && !hasSystemScope(ctx, scopes.ScopeReadDataStorages)) ||
				(found.userRel && !hasSystemScope(ctx, scopes.ScopeReadUsers)) ||
				(found.request && !hasSystemScope(ctx, scopes.ScopeReadRequests)) ||
				(found.project && !hasSystemScope(ctx, scopes.ScopeReadProjects)) {
				return nil, ErrHiddenFilter
			}
		}
		return next(ctx)
	}
}

// Middleware masks Fields, sanitizes RequestExecution.errorMessage, and rejects arguments that probes flags,
// whenever hide reports true for the request.
func Middleware(hide func(context.Context) bool) graphql.FieldMiddleware {
	return func(ctx context.Context, next graphql.Resolver) (any, error) {
		if fc := graphql.GetFieldContext(ctx); fc != nil && len(fc.Args) > 0 && probes(reflect.ValueOf(fc.Args)) && hide(ctx) {
			return nil, ErrHiddenFilter
		}
		res, err := next(ctx)
		if err != nil || res == nil {
			return res, err
		}
		fc := graphql.GetFieldContext(ctx)
		if fc == nil {
			return res, nil
		}
		if fc.Object == "RequestExecution" && fc.Field.Name == "errorMessage" && hide(ctx) {
			switch s := res.(type) {
			case string:
				return SanitizeErrorMessage(s), nil
			case *string:
				if s != nil {
					clean := SanitizeErrorMessage(*s)
					return &clean, nil
				}
			}
			return res, nil
		}
		if !slices.Contains(Fields[fc.Object], fc.Field.Name) || !hide(ctx) {
			return res, nil
		}
		if fc.Field.Definition != nil && fc.Field.Definition.Type.NonNull {
			if _, ok := res.(objects.JSONRawMessage); ok {
				return objects.JSONRawMessage(`{}`), nil // a nil JSON value is null to gqlgen
			}
			return reflect.Zero(reflect.TypeOf(res)).Interface(), nil
		}
		return nil, nil
	}
}

var (
	usageLogWhere    = reflect.TypeFor[ent.UsageLogWhereInput]()
	requestWhere     = reflect.TypeFor[ent.RequestWhereInput]()
	projectWhere     = reflect.TypeFor[ent.ProjectWhereInput]()
	executionWhere   = reflect.TypeFor[ent.RequestExecutionWhereInput]()
	userWhere        = reflect.TypeFor[ent.UserWhereInput]()
	channelWhere     = reflect.TypeFor[ent.ChannelWhereInput]()
	dataStorageWhere = reflect.TypeFor[ent.DataStorageWhereInput]()
	// Every project's requests run through the same channels and data storages.
	sharedWhere = []reflect.Type{channelWhere, dataStorageWhere}
)

type crossTenantProbes struct {
	channel     bool
	dataStorage bool
	userRel     bool
	request     bool
	project     bool
}

func scanCrossTenant(v reflect.Value, out *crossTenantProbes, fromShared bool) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			scanCrossTenant(v.Elem(), out, fromShared)
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			scanCrossTenant(v.Index(i), out, fromShared)
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			scanCrossTenant(it.Value(), out, fromShared)
		}
	case reflect.Struct:
		t := v.Type()
		childShared := fromShared
		switch t {
		case channelWhere:
			out.channel = true
			childShared = true
		case dataStorageWhere:
			out.dataStorage = true
			childShared = true
		case requestWhere, executionWhere, usageLogWhere:
			if fromShared {
				out.request = true
			}
		case projectWhere:
			if fromShared {
				out.project = true
			}
		case userWhere:
			if fromShared {
				out.userRel = true
			}
		}
		for i := range t.NumField() {
			f := v.Field(i)
			if f.IsZero() {
				continue
			}
			name := t.Field(i).Name
			if t == userWhere && strings.HasPrefix(name, "Has") && strings.HasSuffix(name, "With") {
				out.userRel = true
			}
			scanCrossTenant(f, out, childShared)
		}
	}
}

// probes reports whether v, a field's arguments, filters on upstream cost or upstream exchange fields, or reaches records outside the
// current project: through a shared channel or data storage, or through a member's other memberships,
// keys and roles. It looks inside custom inputs too, such as queryRequests(input: {where: ...}).
func probes(v reflect.Value) bool {
	return probesMode(v, true)
}

func probesMode(v reflect.Value, includeUpstream bool) bool {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		return !v.IsNil() && probesMode(v.Elem(), includeUpstream)
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if probesMode(v.Index(i), includeUpstream) {
				return true
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if probesMode(it.Value(), includeUpstream) {
				return true
			}
		}
	case reflect.Struct:
		t := v.Type()
		if slices.Contains(sharedWhere, t) {
			return true
		}
		for i := range t.NumField() {
			f := v.Field(i)
			if f.IsZero() {
				continue
			}
			name := t.Field(i).Name
			switch {
			case includeUpstream && t == usageLogWhere && (strings.HasPrefix(name, "TotalCost") || strings.HasPrefix(name, "CostPriceReferenceID")):
				return true
			case includeUpstream && t == executionWhere && (strings.HasPrefix(name, "ModelID") || strings.HasPrefix(name, "UpstreamModelID") || strings.HasPrefix(name, "RequestURL") || strings.HasPrefix(name, "ErrorMessage")):
				return true
			case t == userWhere && strings.HasPrefix(name, "Has") && strings.HasSuffix(name, "With"):
				return true
			case probesMode(f, includeUpstream):
				return true
			}
		}
	}
	return false
}
