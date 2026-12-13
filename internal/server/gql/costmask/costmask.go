// 职责: GraphQL 字段中间件，调用方不应看到上游成本时，把成本字段改写为 null（可空字段）或 0（非空字段）。
// 关联文件:
//   internal/server/gql/graphql.go
//   internal/server/gql/openapi/graphql.go
//   internal/commercial/cost_visibility.go
// 注意事项:
//   只有商业模块提供 hide 函数时才挂载；商业关闭时 hide 为 nil，两个 GraphQL 端点的行为与上游完全一致。
//   非空字段不能返回 nil：gqlgen 会报 "must not be null" 并把父对象一起置空，所以返回同类型零值。
//   新增成本字段时要加进 Fields，并同步更新对外接口说明。

// Package costmask hides upstream cost fields from callers that are not system viewers.
package costmask

import (
	"context"
	"reflect"
	"slices"

	"github.com/99designs/gqlgen/graphql"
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

// Middleware masks Fields whenever hide reports true for the request.
func Middleware(hide func(context.Context) bool) graphql.FieldMiddleware {
	return func(ctx context.Context, next graphql.Resolver) (any, error) {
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
