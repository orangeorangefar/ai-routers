// 职责: 回归测试：updateMyPassword 校验旧密码按账号计入登录防爆破额度，超限后拒绝且不改密码。
// 关联文件:
//   internal/server/gql/me.resolvers.go
//   internal/server/biz/auth.go
//   internal/server/biz/signin_limiter.go

package gql

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestUpdateMyPasswordLimitsOldPasswordGuesses(t *testing.T) {
	limiter, err := biz.NewSignInLimiter(biz.SignInLimiterParams{CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	require.NoError(t, err)
	fx := newTenantFixture(t, func(d *Dependencies) {
		d.AuthService = biz.NewAuthService(biz.AuthServiceParams{
			SystemService: d.SystemService, APIKeyService: d.APIKeyService, UserService: d.UserService, Ent: d.Ent, SignInLimiter: limiter,
		})
	})
	const mutation = `mutation($old: String!) { updateMyPassword(input: {oldPassword: $old, newPassword: "new-password-123"}) }`
	change := func(token, old string) string {
		_, raw := fx.post(t, token, 0, mutation, map[string]any{"old": old})
		return raw
	}

	for range 5 {
		require.Contains(t, change(fx.tenantToken, "guess"), "incorrect old password")
	}
	raw := change(fx.tenantToken, "test-password")
	require.Equal(t, "TOO_MANY_ATTEMPTS", gjson.Get(raw, "errors.0.extensions.code").String(), raw)
	stored := fx.db.User.GetX(fx.setupCtx, fx.tenant.ID)
	require.NoError(t, biz.VerifyPassword(stored.Password, "test-password"), "a locked check must not change the password")

	raw = change(fx.ownerToken, "test-password")
	require.True(t, gjson.Get(raw, "data.updateMyPassword").Bool(), "the count is per account: %s", raw)
}
