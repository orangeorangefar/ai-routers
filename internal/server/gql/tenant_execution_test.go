// 职责: 回归测试：租户经 node(id) 读不到其他项目的请求执行记录和渠道探测数据，自己项目的执行记录照常可读。
// 关联文件:
//   internal/ent/schema/request_execution.go
//   internal/ent/schema/channel_probe.go
//   internal/server/gql/tenant_isolation_test.go

package gql

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
)

func TestTenantCannotReadOtherProjectsExecutionsOrProbes(t *testing.T) {
	fx := newTenantFixture(t)
	addExecution := func(projectID int, secret string) *ent.RequestExecution {
		req := fx.db.Request.Query().Where(request.ProjectID(projectID)).OnlyX(fx.setupCtx)
		return fx.db.RequestExecution.Create().SetProjectID(projectID).SetRequestID(req.ID).SetChannelID(req.ChannelID).
			SetModelID("gpt-4").SetRequestBody(objects.JSONRawMessage(`{}`)).SetStatus(requestexecution.StatusFailed).
			SetErrorMessage(secret).SaveX(fx.setupCtx)
	}
	victimExec := addExecution(fx.victimProject.ID, "victim-upstream-error")
	tenantExec := addExecution(fx.tenantProject.ID, "tenant-upstream-error")
	probe := fx.db.ChannelProbe.Create().SetChannelID(victimExec.ChannelID).SetTotalRequestCount(42).SetSuccessRequestCount(41).
		SetTimestamp(time.Now().Unix()).SaveX(fx.setupCtx)

	node := func(typ string, id int) map[string]any {
		return map[string]any{"id": fmt.Sprintf("gid://axonhub/%s/%d", typ, id)}
	}
	const execQuery = `query($id: ID!) { node(id: $id) { ... on RequestExecution { errorMessage } } }`
	const probeQuery = `query($id: ID!) { node(id: $id) { ... on ChannelProbe { totalRequestCount } } }`
	const edgeQuery = `{ requests(first: 10) { edges { node { executions(first: 10) { edges { node { errorMessage } } } } } } }`

	raw := fx.tenantPost(t, execQuery, node("RequestExecution", victimExec.ID))
	require.False(t, gjson.Get(raw, "data.node.errorMessage").Exists(), raw)
	require.NotContains(t, raw, "victim-upstream-error")

	raw = fx.tenantPost(t, probeQuery, node("ChannelProbe", probe.ID))
	require.False(t, gjson.Get(raw, "data.node.totalRequestCount").Exists(), raw)

	raw = fx.tenantPost(t, execQuery, node("RequestExecution", tenantExec.ID))
	require.Equal(t, "tenant-upstream-error", gjson.Get(raw, "data.node.errorMessage").String(), raw)
	raw = fx.tenantPost(t, edgeQuery, nil)
	require.Contains(t, raw, "tenant-upstream-error")
	require.NotContains(t, raw, "victim-upstream-error")

	_, raw = fx.post(t, fx.ownerToken, 0, execQuery, node("RequestExecution", victimExec.ID))
	require.Equal(t, "victim-upstream-error", gjson.Get(raw, "data.node.errorMessage").String(), raw)
	_, raw = fx.post(t, fx.ownerToken, 0, probeQuery, node("ChannelProbe", probe.ID))
	require.EqualValues(t, 42, gjson.Get(raw, "data.node.totalRequestCount").Int(), raw)
}
