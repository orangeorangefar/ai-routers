// 职责: 回归测试：登录先按邮箱精确匹配，找不到时只在恰好一个激活账号大小写匹配时采用它。
// 关联文件:
//   internal/server/biz/auth.go
//   internal/server/biz/auth_test.go

package biz

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/pkg/xcache"
)

func TestAuthenticateUserFallsBackToUniqueCaseInsensitiveEmail(t *testing.T) {
	authService, client, cleanup := setupTestAuthService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer cleanup()
	defer client.Close()
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	hashed, err := HashPassword("pw-123456")
	require.NoError(t, err)
	create := func(email string) *ent.User {
		return client.User.Create().SetEmail(email).SetPassword(hashed).SetStatus(user.StatusActivated).SaveX(ctx)
	}
	alice := create("alice@example.test")
	create("bob@example.test")
	legacyBob := create("BOB@example.test")

	got, err := authService.AuthenticateUser(ctx, "Alice@Example.TEST", "pw-123456")
	require.NoError(t, err, "a sign-up stored in lower case must accept the user's own casing")
	require.Equal(t, alice.ID, got.ID)

	got, err = authService.AuthenticateUser(ctx, "BOB@example.test", "pw-123456")
	require.NoError(t, err)
	require.Equal(t, legacyBob.ID, got.ID, "an exact match wins over case-insensitive matches")

	_, err = authService.AuthenticateUser(ctx, "Bob@Example.test", "pw-123456")
	require.ErrorIs(t, err, ErrInvalidPassword, "two case-insensitive matches are ambiguous")

	_, err = authService.AuthenticateUser(ctx, "Alice@Example.TEST", "wrong-password")
	require.ErrorIs(t, err, ErrInvalidPassword)
	_, err = authService.AuthenticateUser(ctx, "nobody@example.test", "pw-123456")
	require.ErrorIs(t, err, ErrInvalidPassword)
}
