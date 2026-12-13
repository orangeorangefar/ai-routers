// 职责: 验证 addUserToProject 只对系统 Owner 和系统级 write_users 开放，越权和用户不存在返回同一个错误，防止按用户 ID 枚举邮箱。
// 关联文件:
//   internal/server/biz/user.go
//   internal/server/gql/axonhub.resolvers.go
//   internal/server/biz/project.go
// 注意事项:
//   商业注册和邀请注册直接写 UserProject，不经过 addUserToProject；最后一段断言 CreateProject 仍让创建者成为项目 Owner。

package gql

import (
	"context"
	"fmt"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestAddUserToProjectCannotEnumerateUsers(t *testing.T) {
	fx := newTenantFixture(t)
	const add = `mutation($u:ID!,$p:ID!){ addUserToProject(input:{userId:$u, projectId:$p}) { id } }`
	vars := func(userID, projectID int) map[string]any {
		return map[string]any{"u": fmt.Sprintf("gid://axonhub/User/%d", userID), "p": fmt.Sprintf("gid://axonhub/Project/%d", projectID)}
	}
	inTenantProject := func(userID int) bool {
		return fx.db.UserProject.Query().Where(userproject.UserIDEQ(userID), userproject.ProjectIDEQ(fx.tenantProject.ID)).ExistX(fx.setupCtx)
	}

	// Attack: attach someone else's account to the tenant's own project, then list project members.
	_, denied := fx.post(t, fx.tenantToken, fx.tenantProject.ID, add, vars(fx.victim.ID, fx.tenantProject.ID))
	require.Equal(t, "FORBIDDEN", gjson.Get(denied, "errors.0.extensions.code").String(), denied)
	require.False(t, inTenantProject(fx.victim.ID))
	_, missing := fx.post(t, fx.tenantToken, fx.tenantProject.ID, add, vars(987654, fx.tenantProject.ID))
	require.Equal(t, denied, missing, "an existing and a missing account must be indistinguishable")

	raw := fx.tenantPost(t, `{ users(first: 50) { edges { node { email } } } }`, nil)
	require.NotContains(t, raw, victimEmail)

	// A user admin learns nothing either from a missing account, and can still add real ones.
	admin := fx.db.User.Create().SetEmail("admin@example.test").SetPassword("x").SetStatus(user.StatusActivated).
		SetScopes([]string{"read_users", "write_users"}).SaveX(fx.setupCtx)
	adminToken := fx.token(t, admin)
	_, adminMissing := fx.post(t, adminToken, 0, add, vars(987654, fx.tenantProject.ID))
	require.Equal(t, denied, adminMissing)
	_, raw = fx.post(t, adminToken, 0, add, vars(fx.victim.ID, fx.tenantProject.ID))
	require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
	require.True(t, inTenantProject(fx.victim.ID))

	third := fx.db.User.Create().SetEmail("third@example.test").SetPassword("x").SaveX(fx.setupCtx)
	_, raw = fx.post(t, fx.ownerToken, 0, add, vars(third.ID, fx.tenantProject.ID))
	require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
	require.True(t, inTenantProject(third.ID))
}

// Registration builds the personal project the way commercial RegisterUser does, without addUserToProject.
func TestRegistrationStillOwnsPersonalProject(t *testing.T) {
	fx := newTenantFixture(t)
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: fx.db})
	newcomer := fx.db.User.Create().SetEmail("newcomer@example.test").SetPassword("x").SaveX(fx.setupCtx)

	proj, err := authz.RunWithSystemBypass(ent.NewContext(context.Background(), fx.db), "test-register", func(ctx context.Context) (*ent.Project, error) {
		return projects.CreateProject(contexts.WithUser(ctx, newcomer), ent.CreateProjectInput{Name: "Personal-newcomer", Description: lo.ToPtr("Personal workspace")})
	})
	require.NoError(t, err)
	membership := fx.db.UserProject.Query().Where(userproject.UserIDEQ(newcomer.ID), userproject.ProjectIDEQ(proj.ID)).OnlyX(fx.setupCtx)
	require.True(t, membership.IsOwner)
}
