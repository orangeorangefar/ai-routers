// 职责: 测试注册模式（open / invite_only / closed）、商业模块关闭时停止商业自助注册但保留上游邀请注册、默认无赠金、个人项目描述不含邮箱。
// 关联文件:
//   internal/commercial/service_register.go
//   internal/commercial/service_accounts.go
//   internal/commercial/service_public.go

package commercial

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
)

func TestRegistrationModes(t *testing.T) {
	svc, client := newAccountsService(t, DefaultConfig())
	ctx := context.Background()
	register := func(email, invite string) (*RegisterResult, error) {
		return svc.RegisterUser(ctx, RegisterInput{Email: email, Password: "password-1", FirstName: "U", InviteCode: invite})
	}

	first, err := register("first@example.com", "NOPE1234")
	require.NoError(t, err, "open sign-up ignores an unknown invite code, as before")
	require.Nil(t, first.Wallet.InvitedByUserID)
	require.Zero(t, first.Wallet.BalanceMicro, "no welcome credit by default")
	require.Zero(t, DefaultConfig().WelcomeCreditMicroUSD)

	_, err = svc.UpdateSettings(ctx, RuntimeSettings{RegistrationMode: "members"})
	require.ErrorIs(t, err, ErrInvalidInput)

	saveSettings(t, svc, func(rs *RuntimeSettings) { rs.RegistrationMode = RegistrationInviteOnly })
	_, err = register("second@example.com", "")
	require.ErrorIs(t, err, ErrInviteCodeRequired)
	_, err = register("second@example.com", "NOPE1234")
	require.ErrorIs(t, err, ErrInvalidInviteCode)
	second, err := register("second@example.com", strings.ToLower(first.Wallet.InviteCode))
	require.NoError(t, err)
	require.Equal(t, first.User.ID.ID, *second.Wallet.InvitedByUserID)

	saveSettings(t, svc, func(rs *RuntimeSettings) { rs.RegistrationMode = RegistrationClosed })
	_, err = register("third@example.com", first.Wallet.InviteCode)
	require.ErrorIs(t, err, ErrRegistrationDisabled)

	saveSettings(t, svc, func(rs *RuntimeSettings) { rs.RegistrationMode, rs.AllowSelfRegistration = RegistrationOpen, false })
	_, err = register("third@example.com", "")
	require.ErrorIs(t, err, ErrRegistrationDisabled, "allow_self_registration=false still closes sign-up")

	projects := client.Project.Query().AllX(authz.WithTestBypass(ctx))
	require.Len(t, projects, 2)
	for _, p := range projects {
		require.Equal(t, "Personal workspace", p.Description, "project descriptions must not carry the email")
	}
}

func TestCommercialDisabledClosesSelfRegistration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := DefaultConfig()
	cfg.Enabled = false
	svc, client := newAccountsService(t, cfg)
	ctx := context.Background()

	router := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(router.Group(""))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/commercial/auth/register",
		strings.NewReader(`{"email":"a@example.com","password":"password-1","firstName":"A"}`)))
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), `"registration_closed"`)
	require.Zero(t, client.User.Query().CountX(authz.WithTestBypass(ctx)))

	brand, err := svc.GetPublicBrand(ctx, "")
	require.NoError(t, err)
	require.False(t, brand.AllowSelfRegistration)
	authCfg, err := svc.GetAuthConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, RegistrationClosed, authCfg.RegistrationMode)

	// Upstream invitation sign-up keeps working: its commercial guard steps aside.
	inv := gin.New()
	inv.POST("/auth/invitations/:token/register", InvitationRegisterGuardMiddleware(svc), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	w = httptest.NewRecorder()
	inv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/auth/invitations/tok/register", nil))
	require.Equal(t, http.StatusNoContent, w.Code)
}
