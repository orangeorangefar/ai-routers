// 职责: 测试会话校验钩子（AuthenticateJWTSession、RefreshJWTToken 调用 SessionValidator）和改密后的 OnPasswordChanged 钩子。
// 关联文件:
//   internal/server/biz/auth.go
//   internal/server/biz/user.go

package biz

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/pkg/xcache"
)

func TestAuthService_SessionValidator(t *testing.T) {
	authService, client, cleanup := setupTestAuthService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer cleanup()
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	u := client.User.Create().SetEmail("session@example.com").SetPassword("x").SetStatus(user.StatusActivated).SaveX(ctx)
	now := time.Now().Truncate(time.Second)
	authTime := now.Add(-25 * 24 * time.Hour)
	token, err := authService.GenerateJWTTokenAt(ctx, u, authTime, authTime)
	require.NoError(t, err)

	got, gotAuthTime, err := authService.AuthenticateJWTSession(ctx, token)
	require.NoError(t, err, "no validator, no change")
	require.Equal(t, u.ID, got.ID)
	require.True(t, authTime.Equal(gotAuthTime))

	var (
		seenUser     int
		seenAuthTime time.Time
		verdict      error
	)
	authService.SessionValidator = func(_ context.Context, userID int, at time.Time) error {
		seenUser, seenAuthTime = userID, at
		return verdict
	}
	_, err = authService.AuthenticateJWTToken(ctx, token)
	require.NoError(t, err)
	require.Equal(t, u.ID, seenUser)
	require.True(t, authTime.Equal(seenAuthTime))

	verdict = fmt.Errorf("%w: revoked", ErrInvalidJWT)
	_, err = authService.AuthenticateJWTToken(ctx, token)
	require.ErrorIs(t, err, ErrInvalidJWT)
	refreshed, renewed, err := authService.RefreshJWTToken(ctx, token, now)
	require.ErrorIs(t, err, ErrInvalidJWT, "a rejected session is not renewed")
	require.False(t, renewed)
	require.Empty(t, refreshed)

	verdict = errors.New("revocation store unavailable")
	_, err = authService.AuthenticateJWTToken(ctx, token)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrInvalidJWT, "a validator failure is a server error, not a bad token")

	sessionCtx := WithSessionAuthTime(ctx, authTime)
	recorded, ok := SessionAuthTime(sessionCtx)
	require.True(t, ok)
	require.True(t, authTime.Equal(recorded))
	_, ok = SessionAuthTime(WithSessionAuthTime(ctx, time.Time{}))
	require.False(t, ok, "legacy tokens have no auth_time")
}

func TestUserService_OnPasswordChanged(t *testing.T) {
	userService, client := setupTestUserService(t)
	defer client.Close()

	setup := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	owner := createOwnerUser(t, setup, client)
	target := client.User.Create().SetEmail("target@example.com").SetPassword("password").SetStatus(user.StatusActivated).SaveX(setup)

	var changed []int
	userService.OnPasswordChanged = func(_ context.Context, id int) { changed = append(changed, id) }

	ownerCtx := contexts.WithUser(setup, owner)
	_, err := userService.UpdateUser(ownerCtx, target.ID, ent.UpdateUserInput{FirstName: lo.ToPtr("renamed")})
	require.NoError(t, err)
	require.Empty(t, changed, "only password changes fire the hook")
	_, err = userService.UpdateUser(ownerCtx, target.ID, ent.UpdateUserInput{Password: lo.ToPtr("new-password-1")})
	require.NoError(t, err)
	require.Equal(t, []int{target.ID}, changed)

	// updateMyPassword runs inside the GraphQL operation's transaction: the hook waits for the commit.
	tx, err := client.Tx(setup)
	require.NoError(t, err)
	self := contexts.WithUser(authz.NewUserContext(ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx), target.ID), target)
	_, err = userService.UpdateOwnProfile(self, ent.UpdateUserInput{Password: lo.ToPtr("new-password-2")})
	require.NoError(t, err)
	require.Len(t, changed, 1, "not before the commit")
	require.NoError(t, tx.Commit())
	require.Equal(t, []int{target.ID, target.ID}, changed)

	require.NoError(t, userService.ResetPassword(setup, target.ID, "new-password-3"))
	require.Equal(t, []int{target.ID, target.ID, target.ID}, changed)
	require.NoError(t, VerifyPassword(client.User.GetX(setup, target.ID).Password, "new-password-3"))
}
