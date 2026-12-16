// 职责: 测试邀请列表里被邀请人邮箱的打码：非 Owner 只看到首字符和域名，Owner 看到完整邮箱。
// 关联文件:
//   internal/commercial/handlers_invites.go
//   internal/commercial/service_users.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
)

func TestMaskEmail(t *testing.T) {
	for in, want := range map[string]string{
		"alice@example.com": "a***@example.com",
		"李雷@例子.cn":          "李***@例子.cn",
		"x@y":               "x***@y",
		"":                  "",
		"no-at-sign":        "***",
		"@example.com":      "***",
	} {
		require.Equal(t, want, maskEmail(in), in)
	}
}

func TestMyInvitesMaskInviteeEmails(t *testing.T) {
	svc, client := newAccountsService(t, DefaultConfig())
	ctx := context.Background()
	bypass := authz.WithTestBypass(ctx)
	inviter := client.User.Create().SetEmail("inviter@example.com").SetPassword("x").SaveX(bypass)
	invitee := client.User.Create().SetEmail("bob.smith@example.org").SetPassword("x").SaveX(bypass)
	owner := client.User.Create().SetEmail("owner@example.com").SetPassword("x").SetIsOwner(true).SaveX(bypass)
	for i, inviterID := range []int{inviter.ID, owner.ID} {
		_, err := svc.store.db.ExecContext(ctx, svc.store.rebind(`INSERT INTO commercial_rebates
			(inviter_user_id, invitee_user_id, order_id, order_amount_micro, rebate_amount_micro, rebate_mode, created_at)
			VALUES (?, ?, ?, 10000000, 1000000, 'percent', ?)`), inviterID, invitee.ID, 900+i, time.Now().UTC())
		require.NoError(t, err)
	}

	emails := func(u *ent.User) []string {
		w := serveJSONValue(t, newContentRouter(svc, u), http.MethodGet, "/admin/commercial/invites", nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp struct {
			Records []RebateRecord `json:"records"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		out := []string{}
		for _, r := range resp.Records {
			out = append(out, r.InviteeEmail)
		}
		return out
	}
	require.Equal(t, []string{"b***@example.org"}, emails(inviter))
	require.Equal(t, []string{"bob.smith@example.org"}, emails(owner), "the system Owner sees the full address")
}
