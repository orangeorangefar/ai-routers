// 职责: 验证 Phase 5A 公告置顶排序、审核命中记录留存清理与 commercial.require_redis 启动 fail-fast 行为。
// 关联文件:
//   internal/commercial/site.go
//   internal/commercial/moderation.go
//   internal/commercial/fx_module.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package commercial

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/fx/fxtest"

	"github.com/looplj/axonhub/internal/pkg/xcache"
)

func TestAnnouncementPinnedOrdering(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)

	a1, err := store.CreateAnnouncement(ctx, Announcement{TitleZh: "旧置顶", TitleEn: "Old pinned", BodyZh: "b", BodyEn: "b", Level: "info", Pinned: true, Enabled: true})
	require.NoError(t, err)
	require.True(t, a1.Pinned)

	a2, err := store.CreateAnnouncement(ctx, Announcement{TitleZh: "新普通", TitleEn: "New normal", BodyZh: "b", BodyEn: "b", Level: "info", Pinned: false, Enabled: true})
	require.NoError(t, err)
	require.False(t, a2.Pinned)

	active, err := store.ListActiveAnnouncements(ctx, time.Now().UTC())
	require.NoError(t, err)
	require.Len(t, active, 2)
	require.Equal(t, a1.ID, active[0].ID)

	items, total, err := store.ListAnnouncements(ctx, 10, 0)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Equal(t, a1.ID, items[0].ID)

	a1.Pinned = false
	updated, err := store.UpdateAnnouncement(ctx, *a1)
	require.NoError(t, err)
	require.False(t, updated.Pinned)

	active, err = store.ListActiveAnnouncements(ctx, time.Now().UTC())
	require.NoError(t, err)
	require.Equal(t, a2.ID, active[0].ID)
}

func TestPruneModerationHits(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	now := time.Now().UTC()

	require.NoError(t, store.InsertModerationHit(ctx, ModerationHit{CreatedAt: now.AddDate(0, 0, -200), UserID: 1, Rule: "old", Action: "block"}))
	require.NoError(t, store.InsertModerationHit(ctx, ModerationHit{CreatedAt: now.AddDate(0, 0, -5), UserID: 1, Rule: "new", Action: "block"}))

	n, err := store.PruneModerationHits(ctx, now.AddDate(0, 0, -180))
	require.NoError(t, err)
	require.EqualValues(t, 1, n)

	hits, total, err := store.ListModerationHits(ctx, 10, 0)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Equal(t, "new", hits[0].Rule)
}

func TestProvideRuntimeBackends_RequireRedis(t *testing.T) {
	lc := fxtest.NewLifecycle(t)
	cfg := DefaultConfig()
	cfg.RequireRedis = true

	_, err := provideRuntimeBackends(lc, cfg, xcache.Config{})
	require.Error(t, err)

	// Disabled commercial module must not block startup on RequireRedis.
	cfg.Enabled = false
	backendsDisabled, err := provideRuntimeBackends(lc, cfg, xcache.Config{})
	require.NoError(t, err)
	_, ok := backendsDisabled.Reservations.(*MemoryReservationStore)
	require.True(t, ok)

	cfg.Enabled = true
	cfg.RequireRedis = false
	backends, err := provideRuntimeBackends(lc, cfg, xcache.Config{})
	require.NoError(t, err)
	_, ok = backends.Reservations.(*MemoryReservationStore)
	require.True(t, ok)
}
