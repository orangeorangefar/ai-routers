// 职责: GraphQL 字段中间件，调用方不应看到上游成本时，把成本字段改写为 null（可空字段）或 0（非空字段），并拒绝能反推隐藏数据的 where 过滤条件。
// 关联文件:
//   internal/server/gql/graphql.go
//   internal/server/gql/openapi/graphql.go
//   internal/commercial/cost_visibility.go
// 注意事项:
//   只有商业模块提供 hide 函数时才挂载；商业关闭时 hide 为 nil，两个 GraphQL 端点的行为与上游完全一致。
//   非空字段不能返回 nil：gqlgen 会报 "must not be null" 并把父对象一起置空，所以返回同类型零值。
//   新增成本字段时要加进 Fields，可过滤的成本字段还要让 probes 认得，并同步更新对外接口说明。
//   ent 的 hasXWith 过滤是普通 SQL 子查询，不经过被连实体的隐私策略，只看返回条数就能逐位试出值，所以只能在入参上拦。

// Package costmask hides upstream cost fields from callers that are not system viewers.
package costmask

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/99designs/gqlgen/graphql"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/privacy"
)

// Fields lists the upstream cost fields per GraphQL object type, across the admin and OpenAPI schemas.
var Fields = map[string][]string{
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
var ErrHiddenFilter = fmt.Errorf("%w: filters on upstream cost, channels, data storages or members' other memberships need system read access", privacy.Deny)

// Middleware masks Fields, and rejects arguments that probes flags, whenever hide reports true for the request.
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
		if fc == nil || !slices.Contains(Fields[fc.Object], fc.Field.Name) || !hide(ctx) {
			return res, nil
		}
		if fc.Field.Definition != nil && fc.Field.Definition.Type.NonNull {
			return reflect.Zero(reflect.TypeOf(res)).Interface(), nil
		}
		return nil, nil
	}
}

var (
	usageLogWhere = reflect.TypeFor[ent.UsageLogWhereInput]()
	userWhere     = reflect.TypeFor[ent.UserWhereInput]()
	// Every project's requests run through the same channels and data storages.
	sharedWhere = []reflect.Type{reflect.TypeFor[ent.ChannelWhereInput](), reflect.TypeFor[ent.DataStorageWhereInput]()}
)

// probes reports whether v, a field's arguments, filters on upstream cost or reaches records outside the
// current project: through a shared channel or data storage, or through a member's other memberships,
// keys and roles. It looks inside custom inputs too, such as queryRequests(input: {where: ...}).
func probes(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		return !v.IsNil() && probes(v.Elem())
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if probes(v.Index(i)) {
				return true
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if probes(it.Value()) {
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
			case t == usageLogWhere && (strings.HasPrefix(name, "TotalCost") || strings.HasPrefix(name, "CostPriceReferenceID")):
				return true
			case t == userWhere && strings.HasPrefix(name, "Has") && strings.HasSuffix(name, "With"):
				return true
			case probes(f):
				return true
			}
		}
	}
	return false
}
