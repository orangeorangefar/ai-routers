// 职责: 回归测试：租户经 node(id) 读不到其他项目的请求执行记录和渠道探测数据，自己项目的执行记录照常可读；商业模式下读不到执行记录里的上游请求头、请求体、URL、模型名和原始响应。
// 关联文件:
//   internal/ent/schema/request_execution.go
//   internal/ent/schema/channel_probe.go
//   internal/server/gql/tenant_isolation_test.go
//   internal/server/gql/costmask/costmask.go

package gql

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/commercial"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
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

func TestTenantExecutionHidesUpstreamExchange(t *testing.T) {
	const (
		overrideToken = "helicone-override-token"
		upstreamURL   = "https://relay.internal.example/v1/chat/completions"
		upstreamCost  = "0.004242"
	)
	const query = `{ requests(first: 10) { edges { node { modelID responseHeaders executions(first: 10) { edges { node {
		modelID upstreamModelID requestHeaders requestURL requestBody responseHeaders responseBody responseChunks errorMessage } } } } } } }`
	seed := func(fx *tenantFixture) {
		fx.db.DataStorage.Create().SetName("Primary").SetDescription("database").SetPrimary(true).
			SetType(datastorage.TypeDatabase).SetSettings(&objects.DataStorageSettings{}).SaveX(fx.setupCtx)
		req := fx.db.Request.Query().Where(request.ProjectID(fx.tenantProject.ID)).OnlyX(fx.setupCtx)
		upstreamHeaders := objects.JSONRawMessage(`{"Openai-Organization":["org-upstream-account"]}`)
		fx.db.Request.UpdateOne(req).SetResponseHeaders(upstreamHeaders).ExecX(fx.setupCtx)
		fx.db.RequestExecution.Create().SetProjectID(fx.tenantProject.ID).SetRequestID(req.ID).SetChannelID(req.ChannelID).
			SetModelID("gpt-4-mapped-upstream").SetUpstreamModelID("gpt-4-reported-upstream").SetStatus(requestexecution.StatusCompleted).
			SetRequestHeaders(objects.JSONRawMessage(`{"Helicone-Auth":["` + overrideToken + `"]}`)).
			SetRequestURL(upstreamURL).
			SetRequestBody(objects.JSONRawMessage(`{"user":"` + overrideToken + `"}`)).
			SetResponseHeaders(upstreamHeaders).
			SetResponseBody(objects.JSONRawMessage(`{"usage":{"cost":` + upstreamCost + `}}`)).
			SetResponseChunks([]objects.JSONRawMessage{objects.JSONRawMessage(`{"usage":{"cost":` + upstreamCost + `}}`)}).
			SetErrorMessage("upstream rejected the request").
			SaveX(fx.setupCtx)
	}
	secrets := []string{overrideToken, "relay.internal.example", "org-upstream-account", "gpt-4-mapped-upstream", "gpt-4-reported-upstream"}
	withBodies := func(d *Dependencies) {
		cache := xcache.Config{Mode: xcache.ModeMemory}
		storage := biz.NewDataStorageService(biz.DataStorageServiceParams{Client: d.Ent, SystemService: d.SystemService, CacheConfig: cache})
		d.RequestService = biz.NewRequestService(d.Ent, cache, d.SystemService, nil, storage, biz.NewLiveStreamRegistry())
	}
	withHook := func(d *Dependencies) { d.HideUpstreamCost = commercial.HideUpstreamCost }

	t.Run("tenant sees the request but not the upstream exchange", func(t *testing.T) {
		fx := newTenantFixture(t, withBodies, withHook)
		seed(fx)
		raw := fx.tenantPost(t, query, nil)
		require.False(t, gjson.Get(raw, "errors").Exists(), raw)
		req := gjson.Get(raw, "data.requests.edges.0.node")
		require.Equal(t, "gpt-4", req.Get("modelID").String(), raw)
		require.Equal(t, gjson.Null, req.Get("responseHeaders").Type, raw)
		exec := req.Get("executions.edges.0.node")
		require.Equal(t, "upstream rejected the request", exec.Get("errorMessage").String(), raw)
		require.JSONEq(t, `{}`, exec.Get("requestBody").Raw, "a non-null field stays valid JSON")
		for _, f := range []string{"upstreamModelID", "requestHeaders", "requestURL", "responseHeaders", "responseBody", "responseChunks"} {
			require.Truef(t, exec.Get(f).Exists() && exec.Get(f).Type == gjson.Null, "%s must be null: %s", f, raw)
		}
		require.Empty(t, exec.Get("modelID").String(), raw)
		for _, secret := range append(secrets, upstreamCost) {
			require.NotContains(t, raw, secret)
		}
	})

	t.Run("system owner keeps the upstream exchange", func(t *testing.T) {
		fx := newTenantFixture(t, withBodies, withHook)
		seed(fx)
		_, raw := fx.post(t, fx.ownerToken, fx.tenantProject.ID, query, nil)
		require.False(t, gjson.Get(raw, "errors").Exists(), raw)
		for _, secret := range secrets {
			require.Contains(t, raw, secret)
		}
	})

	t.Run("without the hook upstream behavior is unchanged", func(t *testing.T) {
		fx := newTenantFixture(t, withBodies)
		seed(fx)
		raw := fx.tenantPost(t, query, nil)
		require.False(t, gjson.Get(raw, "errors").Exists(), raw)
		require.Contains(t, raw, upstreamURL)
		require.Contains(t, raw, overrideToken)
	})
}
