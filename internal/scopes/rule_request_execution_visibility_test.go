// 职责: 回归测试：请求执行记录的可见范围与父请求一致，成员看不到别人的 playground 请求和别的项目的执行记录。
// 关联文件:
//   internal/ent/schema/request_execution.go
//   internal/scopes/rule_user_project_scope_requests.go
//   internal/scopes/rule_user_project_scope_requests_isolation_test.go

package scopes_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
)

func TestRequestExecutionsFollowParentRequestVisibility(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:request_execution_visibility?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })

	const projectID, otherProjectID = 100, 200
	setupCtx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	execute := func(projectID, userID int, source request.Source) *ent.Request {
		req := client.Request.Create().SetProjectID(projectID).SetUserID(userID).SetSource(source).SetModelID("m").
			SetRequestBody([]byte(`{}`)).SetStatus(request.StatusCompleted).SaveX(setupCtx)
		client.RequestExecution.Create().SetProjectID(projectID).SetRequestID(req.ID).SetModelID("m").
			SetRequestBody([]byte(`{}`)).SetStatus(requestexecution.StatusCompleted).SaveX(setupCtx)
		return req
	}
	own := execute(projectID, 1, request.SourcePlayground)
	other := execute(projectID, 2, request.SourcePlayground)
	api := execute(projectID, 2, request.SourceAPI)
	execute(otherProjectID, 1, request.SourceAPI)

	visible := func(user *ent.User) []int {
		ctx := ent.NewContext(contexts.WithProjectID(contexts.WithUser(context.Background(), user), projectID), client)
		executions, err := client.RequestExecution.Query().All(ctx)
		require.NoError(t, err)
		ids := make([]*ent.Request, len(executions))
		for i, e := range executions {
			ids[i] = &ent.Request{ID: e.RequestID}
		}
		return sortedRequestIDs(ids)
	}

	require.Equal(t, []int{own.ID, api.ID}, visible(projectRequestUser(1, projectID, false, nil)))
	require.Equal(t, []int{own.ID, other.ID, api.ID}, visible(projectRequestUser(3, projectID, true, nil)))

	outsider := &ent.User{ID: 4}
	ctx := ent.NewContext(contexts.WithProjectID(contexts.WithUser(context.Background(), outsider), projectID), client)
	_, err := client.RequestExecution.Query().All(ctx)
	require.Error(t, err, "a user without request scopes must be denied")
}
