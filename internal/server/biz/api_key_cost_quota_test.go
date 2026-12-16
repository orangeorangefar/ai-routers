// 职责: 回归测试：看不到上游成本的调用方不能在 API Key 配置或配置模板里设置成本配额，商业关闭时行为不变。
// 关联文件:
//   internal/server/biz/api_key.go
//   internal/server/biz/api_key_profile_template.go
//   internal/commercial/cost_visibility.go

package biz

import (
	"context"
	"errors"
	"testing"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/scopes"
)

func TestCostQuotaRequiresUpstreamCostVisibility(t *testing.T) {
	_, client := setupTestAPIKeyService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()
	base := ent.NewContext(t.Context(), client)
	setup := authz.WithTestBypass(base)
	owner := createOwnerUser(t, setup, client)
	project := client.Project.Create().SetName("Personal").SaveX(setup)
	tenant := client.User.Create().SetEmail("tenant@test.com").SetPassword("password").SaveX(setup)
	tenant.Edges.ProjectUsers = []*ent.UserProject{client.UserProject.Create().
		SetUserID(tenant.ID).SetProjectID(project.ID).SetIsOwner(true).SaveX(setup)}
	key := client.APIKey.Create().SetUserID(tenant.ID).SetProjectID(project.ID).
		SetType(apikey.TypeUser).SetName("Key").SetKey("test-cost-quota-key").SaveX(setup)
	contextFor := func(caller *ent.User) context.Context {
		return contexts.WithProjectID(contexts.WithUser(authz.NewUserContext(base, caller.ID), caller), project.ID)
	}

	// The commercial module's rule (commercial.HideUpstreamCost); biz cannot import it.
	hidden := func(ctx context.Context) bool {
		return !authz.HasScope(ctx, scopes.ScopeReadChannels) && !authz.HasScope(ctx, scopes.ScopeReadDashboard)
	}
	quota := func(cost *decimal.Decimal) *objects.APIKeyQuota {
		return &objects.APIKeyQuota{Requests: lo.ToPtr(int64(10)), Cost: cost, Period: objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime}}
	}
	profiles := func(cost *decimal.Decimal) objects.APIKeyProfiles {
		return objects.APIKeyProfiles{ActiveProfile: "p", Profiles: []objects.APIKeyProfile{{Name: "p", ModelMappings: []objects.ModelMapping{}, Quota: quota(cost)}}}
	}
	cost := lo.ToPtr(decimal.NewFromInt(5))
	requireForbidden := func(t *testing.T, err error) {
		t.Helper()
		coded, ok := errors.AsType[*xerrors.CodedError](err)
		require.Truef(t, ok, "want a coded error, got %v", err)
		require.Equal(t, xerrors.ErrCodeForbidden, coded.Code)
	}

	commercial := NewAPIKeyService(APIKeyServiceParams{
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory}, Ent: client,
		ProjectService: &ProjectService{ProjectCache: xcache.NewFromConfig[xcache.Entry[ent.Project]](xcache.Config{Mode: xcache.ModeMemory})},
		KeyPrefix:      "ah", HideUpstreamCost: hidden,
	})
	defer commercial.Stop()
	templates := NewAPIKeyProfileTemplateService(APIKeyProfileTemplateServiceParams{Ent: client, HideUpstreamCost: hidden})

	t.Run("tenant cannot set a cost quota", func(t *testing.T) {
		_, err := commercial.UpdateAPIKeyProfiles(contextFor(tenant), key.ID, profiles(cost))
		requireForbidden(t, err)
		_, err = templates.CreateTemplate(contextFor(tenant), ent.CreateAPIKeyProfileTemplateInput{Name: "t", ProjectID: project.ID},
			&objects.APIKeyProfile{ModelMappings: []objects.ModelMapping{}, Quota: quota(cost)})
		requireForbidden(t, err)
	})

	t.Run("tenant keeps the other quota kinds", func(t *testing.T) {
		_, err := commercial.UpdateAPIKeyProfiles(contextFor(tenant), key.ID, profiles(nil))
		require.NoError(t, err)
	})

	t.Run("tenant cannot load a template that carries a cost quota", func(t *testing.T) {
		tmpl, err := templates.CreateTemplate(contextFor(owner), ent.CreateAPIKeyProfileTemplateInput{Name: "with-cost", ProjectID: project.ID},
			&objects.APIKeyProfile{ModelMappings: []objects.ModelMapping{}, Quota: quota(cost)})
		require.NoError(t, err, "a system owner can still set cost quotas")
		_, err = templates.LoadTemplate(contextFor(tenant), tmpl.ID, key.ID)
		requireForbidden(t, err)
	})

	t.Run("commercial off keeps upstream behavior", func(t *testing.T) {
		upstream := NewAPIKeyService(APIKeyServiceParams{
			CacheConfig: xcache.Config{Mode: xcache.ModeMemory}, Ent: client,
			ProjectService: &ProjectService{ProjectCache: xcache.NewFromConfig[xcache.Entry[ent.Project]](xcache.Config{Mode: xcache.ModeMemory})},
			KeyPrefix:      "ah",
		})
		defer upstream.Stop()
		_, err := upstream.UpdateAPIKeyProfiles(contextFor(tenant), key.ID, profiles(cost))
		require.NoError(t, err)
	})
}
