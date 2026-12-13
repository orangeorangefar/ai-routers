// 职责: 验证 probes 能在任意嵌套的入参里认出成本过滤和跨项目的边过滤，并放过前端实际使用的普通过滤。
// 关联文件:
//   internal/server/gql/costmask/costmask.go

package costmask

import (
	"context"
	"reflect"
	"testing"

	"github.com/99designs/gqlgen/graphql"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/looplj/axonhub/internal/ent"
)

// queryInput stands in for custom inputs that embed a where input, such as QueryRequestInput.
type queryInput struct {
	First *int
	Where *ent.RequestWhereInput
}

func TestProbes(t *testing.T) {
	for name, tc := range map[string]struct {
		args map[string]any
		want bool
	}{
		"no filter":       {map[string]any{"first": new(int)}, false},
		"ordinary filter": {map[string]any{"where": &ent.UsageLogWhereInput{ModelID: lo.ToPtr("gpt-4"), HasRequestWith: []*ent.RequestWhereInput{{}}}}, false},
		// The requests page filters channels this way; it compares IDs and never opens the channel.
		"frontend channel filter": {map[string]any{"where": &ent.RequestWhereInput{Or: []*ent.RequestWhereInput{
			{ChannelIDIn: []int{1}}, {HasExecutionsWith: []*ent.RequestExecutionWhereInput{{ChannelIDIn: []int{1}}}},
		}}}, false},
		"cost":               {map[string]any{"where": &ent.UsageLogWhereInput{Not: &ent.UsageLogWhereInput{TotalCostIsNil: true}}}, true},
		"price reference":    {map[string]any{"where": &ent.UsageLogWhereInput{CostPriceReferenceIDHasPrefix: lo.ToPtr("model_library:")}}, true},
		"channel in custom":  {map[string]any{"input": queryInput{Where: &ent.RequestWhereInput{HasChannelWith: []*ent.ChannelWhereInput{{}}}}}, true},
		"storage":            {map[string]any{"where": &ent.RequestWhereInput{HasDataStorageWith: []*ent.DataStorageWhereInput{{}}}}, true},
		"member memberships": {map[string]any{"where": &ent.APIKeyWhereInput{HasUserWith: []*ent.UserWhereInput{{HasProjectsWith: []*ent.ProjectWhereInput{{}}}}}}, true},
		"member fields":      {map[string]any{"where": &ent.APIKeyWhereInput{HasUserWith: []*ent.UserWhereInput{{EmailContainsFold: lo.ToPtr("a")}}}}, false},
	} {
		require.Equal(t, tc.want, probes(reflect.ValueOf(tc.args)), name)
	}
}

func TestMiddlewareRejectsProbesOnlyWhenHiding(t *testing.T) {
	fc := &graphql.FieldContext{
		Object: "Query",
		Field:  graphql.CollectedField{Field: &ast.Field{Name: "requests"}},
		Args:   map[string]any{"where": &ent.RequestWhereInput{HasChannelWith: []*ent.ChannelWhereInput{{}}}},
	}
	ctx := graphql.WithFieldContext(context.Background(), fc)
	resolved := false
	next := func(context.Context) (any, error) { resolved = true; return "rows", nil }

	_, err := Middleware(func(context.Context) bool { return true })(ctx, next)
	require.ErrorIs(t, err, ErrHiddenFilter)
	require.False(t, resolved, "the query must not run")

	res, err := Middleware(func(context.Context) bool { return false })(ctx, next)
	require.NoError(t, err)
	require.Equal(t, "rows", res)
}
