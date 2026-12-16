// 职责: 测试对账任务：补结算请求路径漏掉的 usage_log（含没有价格按兜底价收的；跳过豁免、零成本、窗口外和宽限期内的），补扣到期估算，
//   水位停在失败行之前、失败三次后跳过并按轮合并告警、货币配置错误时一直保留，以及只有租约持有者能跑和写水位。
// 关联文件:
//   internal/commercial/reconcile.go
//   internal/commercial/billing.go

package commercial

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	entgo "entgo.io/ent"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/migrate"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
)

// reconcileEnv shares one SQLite database between ent and the commercial store, as production does.
type reconcileEnv struct {
	svc     *Service
	store   *Store
	db      *ent.Client
	ctx     context.Context
	r       *reconciler
	project *ent.Project
}

func newReconcileEnv(t *testing.T) *reconcileEnv {
	t.Helper()
	sqlDB := openTestDB(t, t.Name()+"_rec")
	client := enttest.NewClient(t, enttest.WithOptions(ent.Driver(entsql.OpenDB(string(testDialect()), sqlDB))),
		enttest.WithMigrateOptions(migrate.WithGlobalUniqueID(false), migrate.WithForeignKeys(false)))
	store, err := NewStore(context.Background(), sqlDB, string(testDialect()))
	require.NoError(t, err)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), client, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	return &reconcileEnv{svc: svc, store: store, db: client, ctx: ctx, r: newReconciler(svc), project: client.Project.Create().SetName("p").SaveX(ctx)}
}

func (e *reconcileEnv) user(email string, owner bool) *ent.User {
	u := e.db.User.Create().SetEmail(email).SetPassword("x").SetIsOwner(owner).SaveX(e.ctx)
	if owner {
		e.db.UserProject.Create().SetUserID(u.ID).SetProjectID(e.project.ID).SetIsOwner(true).SaveX(e.ctx)
	}
	return u
}

func (e *reconcileEnv) key(u *ent.User) *ent.APIKey {
	return e.db.APIKey.Create().SetUserID(u.ID).SetProjectID(e.project.ID).SetKey("sk-" + u.Email).SetName(u.Email).SetType(apikey.TypeUser).SaveX(e.ctx)
}

// usage writes a usage log age ago, of a request made with key, or in the Playground by player when key is nil.
func (e *reconcileEnv) usage(key *ent.APIKey, player *ent.User, costUSD float64, age time.Duration) *ent.UsageLog {
	rc := e.db.Request.Create().SetModelID("m").SetRequestBody(objects.JSONRawMessage(`{}`)).SetStatus(request.StatusCompleted).SetProjectID(e.project.ID)
	uc := e.db.UsageLog.Create().SetProjectID(e.project.ID).SetModelID("m").SetTotalCost(costUSD).SetTotalTokens(10).SetCreatedAt(time.Now().UTC().Add(-age))
	if key != nil {
		rc.SetAPIKeyID(key.ID)
		uc.SetAPIKeyID(key.ID)
	} else {
		rc.SetUserID(player.ID).SetSource(request.SourcePlayground)
		uc.SetSource("playground")
	}
	return uc.SetRequestID(rc.SaveX(e.ctx).ID).SaveX(e.ctx)
}

func (e *reconcileEnv) watermark(t *testing.T) int64 {
	t.Helper()
	var wm int64
	require.NoError(t, e.store.db.QueryRow(e.store.rebind(`SELECT watermark FROM commercial_job_state WHERE name = ?`), reconcileJob).Scan(&wm))
	return wm
}

func settlementExists(t *testing.T, store *Store, usageLogID int) bool {
	t.Helper()
	var n int
	require.NoError(t, store.db.QueryRow(store.rebind(`SELECT COUNT(*) FROM commercial_usage_settlements WHERE usage_log_id = ?`), usageLogID).Scan(&n))
	return n > 0
}

func TestReconcile_SettlesWhatTheRequestPathMissed(t *testing.T) {
	e := newReconcileEnv(t)
	ctx := context.Background()
	owner, tenant, player := e.user("owner@x", true), e.user("tenant@x", false), e.user("player@x", false)
	tenantKey, ownerKey := e.key(tenant), e.key(owner)
	fund(t, e.store, tenant.ID, 1_000_000)
	fund(t, e.store, player.ID, 1_000_000)

	// Oldest first, as usage logs are written.
	tooOld := e.usage(tenantKey, nil, 0.01, 49*time.Hour)
	missed := e.usage(tenantKey, nil, 0.01, 10*time.Minute) // 12_000 retail
	exempt := e.usage(ownerKey, nil, 0.01, 10*time.Minute)
	free := e.usage(tenantKey, nil, 0, 10*time.Minute)
	settled := e.usage(tenantKey, nil, 0.01, 10*time.Minute)
	e.svc.HandleUsageLogRecorded(ctx, settled)
	playground := e.usage(nil, player, 0.01, 10*time.Minute)
	recent := e.usage(tenantKey, nil, 0.01, 5*time.Second)
	estimateID, _, err := e.store.InsertPendingEstimate(ctx, RequestCharge{Key: "corr:lost-timer", UserID: tenant.ID, ModelID: "m", RetailChargeMicro: 5_000},
		time.Now().In(time.FixedZone("UTC+8", 8*60*60)).Truncate(time.Second).Add(-2*time.Second)) // a server not running in UTC
	require.NoError(t, err)

	require.NoError(t, e.r.reconcile(ctx))
	require.True(t, settlementExists(t, e.store, missed.ID))
	require.True(t, settlementExists(t, e.store, playground.ID))
	require.False(t, settlementExists(t, e.store, exempt.ID), "owners are exempt")
	require.False(t, settlementExists(t, e.store, free.ID))
	require.False(t, settlementExists(t, e.store, tooOld.ID), "outside the window")
	require.False(t, settlementExists(t, e.store, recent.ID), "the request path may still settle it")
	require.EqualValues(t, 1_000_000-12_000-12_000-5_000, walletBalance(t, e.store, tenant.ID), "missed + settled + the due estimate")
	require.EqualValues(t, 1_000_000-12_000, walletBalance(t, e.store, player.ID), "the Playground user pays, not the project owner")
	require.EqualValues(t, playground.ID, e.watermark(t))
	_, charged, err := e.store.ChargeDueEstimate(ctx, estimateID, "", nil)
	require.NoError(t, err)
	require.False(t, charged, "already charged by the sweep")

	require.NoError(t, e.r.reconcile(ctx))
	require.EqualValues(t, 1_000_000-29_000, walletBalance(t, e.store, tenant.ID), "a second run changes nothing")

	// Wait-free grace reduction with >1s margin so MySQL TIMESTAMP (1-second rounding) never hides recent.
	e.svc.cfg.SettlementGrace = time.Second
	require.NoError(t, e.r.reconcile(ctx))
	require.True(t, settlementExists(t, e.store, recent.ID))
	require.EqualValues(t, recent.ID, e.watermark(t))
	require.EqualValues(t, 1_000_000-41_000, walletBalance(t, e.store, tenant.ID))
}

func TestReconcile_ChargesUnpricedUsageAtTheFallbackRate(t *testing.T) {
	e := newReconcileEnv(t)
	ctx := context.Background()
	tenant := e.user("tenant@x", false)
	fund(t, e.store, tenant.ID, 1_000_000)
	unpriced := e.usage(e.key(tenant), nil, 0, 10*time.Minute)
	unpriced = e.db.UsageLog.UpdateOne(unpriced).ClearTotalCost().SetTotalTokens(10_000).SaveX(e.ctx)
	rs, err := e.svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Positive(t, rs.FallbackPer1KMicroUSD)

	require.NoError(t, e.r.reconcile(ctx))
	require.True(t, settlementExists(t, e.store, unpriced.ID))
	require.EqualValues(t, 1_000_000-fallbackRetailMicro(10_000, rs.FallbackPer1KMicroUSD), walletBalance(t, e.store, tenant.ID))
}

func TestReconcile_FailuresHoldTheWatermarkThenAlert(t *testing.T) {
	e := newReconcileEnv(t)
	ctx := context.Background()
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	updateSettings(t, e.svc, func(rs *RuntimeSettings) { rs.AlertWebhookURL = srv.URL })
	tenant, player := e.user("tenant@x", false), e.user("player@x", false)
	failing := e.usage(e.key(tenant), nil, 0.01, 10*time.Minute)
	ok := e.usage(nil, player, 0.01, 10*time.Minute)
	e.db.APIKey.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			if qc := entgo.QueryFromContext(ctx); qc != nil && qc.Op == entgo.OpQueryOnly {
				return nil, errors.New("injected: api key lookup failed")
			}
			return next.Query(ctx, q)
		})
	}))

	for run := 1; run < reconcileMaxFailures; run++ {
		require.NoError(t, e.r.reconcile(ctx))
		require.EqualValues(t, failing.ID-1, e.watermark(t), "run %d: held before the failing usage log", run)
	}
	require.True(t, settlementExists(t, e.store, ok.ID), "rows after a failure still settle")

	require.NoError(t, e.r.reconcile(ctx))
	require.EqualValues(t, ok.ID, e.watermark(t), "skipped after %d failures", reconcileMaxFailures)
	require.False(t, settlementExists(t, e.store, failing.ID))
	deadline := time.After(5 * time.Second)
	for {
		select {
		case h := <-hits:
			var msg alertMessage
			require.NoError(t, json.Unmarshal(h.body, &msg))
			if msg.Key != "reconcile" {
				continue
			}
			require.Equal(t, "settlement_failed", msg.Kind)
			require.Equal(t, []any{float64(failing.ID)}, msg.Payload["usage_log_ids"], "one alert lists every usage log a run gave up on")
			return
		case <-deadline:
			t.Fatal("no settlement_failed/reconcile alert")
		}
	}
}

func TestReconcile_HoldsUsageThroughACurrencyMisconfiguration(t *testing.T) {
	e := newReconcileEnv(t)
	ctx := context.Background()
	tenant := e.user("tenant@x", false)
	fund(t, e.store, tenant.ID, 1_000_000)
	ul := e.usage(e.key(tenant), nil, 0.01, 10*time.Minute)

	useSystemCurrency(e.svc, "EUR")
	for range reconcileMaxFailures + 1 {
		require.NoError(t, e.r.reconcile(ctx))
	}
	require.EqualValues(t, ul.ID-1, e.watermark(t), "held, not given up on")

	useSystemCurrency(e.svc, "USD")
	require.NoError(t, e.r.reconcile(ctx))
	require.True(t, settlementExists(t, e.store, ul.ID), "settled once the currency is fixed")
	require.EqualValues(t, ul.ID, e.watermark(t))
}

func TestReconcile_RetriesWhenThePlaygroundUserLookupFails(t *testing.T) {
	e := newReconcileEnv(t)
	e.user("owner@x", true) // the exempt project owner must not become the payer on errors
	ul := e.usage(nil, e.user("player@x", false), 0.01, 10*time.Minute)
	e.db.Request.Intercept(ent.InterceptFunc(func(ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(context.Context, ent.Query) (ent.Value, error) {
			return nil, errors.New("injected: request lookup failed")
		})
	}))

	require.NoError(t, e.r.reconcile(context.Background()))
	require.False(t, settlementExists(t, e.store, ul.ID))
	require.EqualValues(t, ul.ID-1, e.watermark(t), "held for a retry")
}

func TestReconcile_BillsUsageOfADeletedKeyToItsUser(t *testing.T) {
	e := newReconcileEnv(t)
	e.user("owner@x", true)
	tenant := e.user("tenant@x", false)
	fund(t, e.store, tenant.ID, 1_000_000)
	key := e.key(tenant)
	ul := e.usage(key, nil, 0.01, 10*time.Minute)
	require.NoError(t, e.db.APIKey.DeleteOneID(key.ID).Exec(e.ctx))

	require.NoError(t, e.r.reconcile(context.Background()))
	require.True(t, settlementExists(t, e.store, ul.ID))
	require.EqualValues(t, 1_000_000-12_000, walletBalance(t, e.store, tenant.ID), "not the exempt project owner")
}

func TestReconcile_OnlyTheLeaseHolderRuns(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t0 := time.Now().UTC()
	acquire := func(holder string, at time.Duration) (int64, bool) {
		wm, ok, err := store.acquireJobLease(ctx, "job", holder, t0.Add(at), t0.Add(at+10*time.Minute))
		require.NoError(t, err)
		return wm, ok
	}

	wm, ok := acquire("a", 0)
	require.True(t, ok)
	require.Zero(t, wm)
	_, ok = acquire("b", time.Minute)
	require.False(t, ok, "a holds the lease")
	require.NoError(t, store.saveJobWatermark(ctx, "job", "a", 42))
	wm, ok = acquire("a", 5*time.Minute)
	require.True(t, ok, "the holder renews")
	require.EqualValues(t, 42, wm)

	wm, ok = acquire("b", 16*time.Minute) // a's lease ended at 15m
	require.True(t, ok)
	require.EqualValues(t, 42, wm)
	require.NoError(t, store.saveJobWatermark(ctx, "job", "a", 99))
	wm, _ = acquire("b", 17*time.Minute)
	require.EqualValues(t, 42, wm, "a lost the lease: its watermark does not count")
	_, ok = acquire("b", 17*time.Minute)
	require.True(t, ok, "renewing within the second: MySQL reports no changed row")
}

func TestReconciler_StartsAndStopsWithTheLifecycle(t *testing.T) {
	e := newReconcileEnv(t)
	e.svc.cfg.ReconcileInterval = 10 * time.Millisecond
	r := newReconciler(e.svc)
	require.NoError(t, r.start(context.Background()))
	require.Eventually(t, func() bool {
		var holder string
		err := e.store.db.QueryRow(e.store.rebind(`SELECT holder FROM commercial_job_state WHERE name = ?`), reconcileJob).Scan(&holder)
		return err == nil && holder == r.holder
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, r.stop(context.Background()))

	e.svc.cfg.Enabled = false
	off := newReconciler(e.svc)
	require.NoError(t, off.start(context.Background()))
	require.Nil(t, off.done, "nothing runs when the commercial layer is off")
	require.NoError(t, off.stop(context.Background()))
}
