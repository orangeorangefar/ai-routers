// 职责: 对账任务：定时补结算请求路径漏掉的 usage_log，并补扣宽限期已过的待扣估算；多实例下用数据库租约保证同一时刻只有一个实例在跑。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/billing_estimate.go
//   internal/commercial/store_charges.go
//   internal/commercial/fx_module.go
// 注意事项:
//   只扫最近 reconcile_window（默认 48h）内要收费（total_cost > 0，或没有价格、total_cost 为 NULL 而有 token 按兜底价收）、
//   没有结算记录、写入已超过宽限期的 usage_log；
//   结算走与请求路径相同的 settleUsageLog（付款人、豁免、白名单口径一致），SettleUsage 按 usage_log_id 幂等。
//   水位存在 commercial_job_state，停在第一条结算失败的 usage_log 之前；同一条连续失败 3 次后跳过它，一轮里跳过的合成一条
//   settlement_failed/reconcile 告警，列出全部 ID；整轮连续失败 3 次也告警。失败计数在内存里，重启后重新计。
//   系统货币或汇率配置错误（ErrUnsupportedCurrency）对每条日志都一样、自己会告警，不计次数：日志一直留着，配置修好后补结算，
//   超出窗口才放弃。停机取消的失败也不计。
//   usage_logs.created_at 由 ent 按 UTC 写入，SQLite 按字符串比较时间，所以时间参数一律用 UTC。
//   租约期为两个周期，按进程级 holder 续期；租约被别的实例拿走后，本实例写水位不生效。
//   是否拿到租约靠读回 holder 判断，不看 RowsAffected：MySQL 只数值真正变化的行，同一秒内续期一行都不变。

package commercial

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/log"
)

const (
	reconcileJob         = "reconcile"
	reconcileMaxFailures = 3  // failures of a usage log, or of whole runs in a row, before alerting
	reconcileMaxPages    = 10 // batches per run, so a backlog drains without one run holding on for long
)

func migrateJobState(ctx context.Context, tx *sql.Tx, d dialect) error {
	_, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_job_state (
		name %s NOT NULL PRIMARY KEY,
		holder %s NOT NULL DEFAULT '',
		lease_until TIMESTAMP NULL,
		watermark BIGINT NOT NULL DEFAULT 0,
		updated_at TIMESTAMP NOT NULL
	)`, d.varchar(64), d.varchar(64)))
	return err
}

func migrateReconcileFailures(ctx context.Context, tx *sql.Tx, _ dialect) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS commercial_reconcile_failures (
		usage_log_id BIGINT PRIMARY KEY,
		failures INTEGER NOT NULL DEFAULT 0,
		skipped BOOLEAN NOT NULL DEFAULT FALSE,
		last_error TEXT NOT NULL,
		updated_at TIMESTAMP NOT NULL
	)`)
	return err
}

func (s *Store) recordReconcileFailure(ctx context.Context, usageLogID int, errMsg string, now time.Time) (int, bool, error) {
	if runes := []rune(errMsg); len(runes) > 1000 {
		errMsg = string(runes[:1000])
	}
	now = now.UTC()
	initialSkipped := 1 >= reconcileMaxFailures
	var (
		count   int
		skipped bool
	)
	if s.dialect == "mysql" {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return 0, false, err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `INSERT INTO commercial_reconcile_failures (usage_log_id, failures, skipped, last_error, updated_at)
			VALUES (?, 1, ?, ?, ?)
			ON DUPLICATE KEY UPDATE skipped = (failures + 1 >= ?), failures = failures + 1, last_error = ?, updated_at = ?`,
			usageLogID, initialSkipped, errMsg, now, reconcileMaxFailures, errMsg, now); err != nil {
			return 0, false, err
		}
		if err := tx.QueryRowContext(ctx, `SELECT failures, skipped FROM commercial_reconcile_failures WHERE usage_log_id = ?`, usageLogID).Scan(&count, &skipped); err != nil {
			return 0, false, err
		}
		return count, skipped, tx.Commit()
	}
	q := s.rebind(`INSERT INTO commercial_reconcile_failures (usage_log_id, failures, skipped, last_error, updated_at)
		VALUES (?, 1, ?, ?, ?)
		ON CONFLICT(usage_log_id) DO UPDATE SET
			failures = commercial_reconcile_failures.failures + 1,
			skipped = (commercial_reconcile_failures.failures + 1 >= ?),
			last_error = excluded.last_error,
			updated_at = excluded.updated_at
		RETURNING failures, skipped`)
	if err := s.db.QueryRowContext(ctx, q, usageLogID, initialSkipped, errMsg, now, reconcileMaxFailures).Scan(&count, &skipped); err != nil {
		return 0, false, err
	}
	return count, skipped, nil
}

func (s *Store) clearReconcileFailure(ctx context.Context, usageLogID int) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM commercial_reconcile_failures WHERE usage_log_id = ?`), usageLogID)
	return err
}

// acquireJobLease takes or renews holder's lease on job name until leaseUntil and returns the job's watermark;
// ok is false while another holder's lease runs.
func (s *Store) acquireJobLease(ctx context.Context, name, holder string, now, leaseUntil time.Time) (watermark int64, ok bool, err error) {
	insert := s.rebind(`INSERT INTO commercial_job_state (name, holder, watermark, updated_at) VALUES (?, '', 0, ?) ON CONFLICT(name) DO NOTHING`)
	if s.dialect == "mysql" {
		insert = `INSERT INTO commercial_job_state (name, holder, watermark, updated_at) VALUES (?, '', 0, ?) ON DUPLICATE KEY UPDATE name = name`
	}
	if _, err := s.db.ExecContext(ctx, insert, name, now); err != nil {
		return 0, false, err
	}
	if _, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_job_state SET holder = ?, lease_until = ?, updated_at = ?
		WHERE name = ? AND (holder = ? OR lease_until IS NULL OR lease_until < ?)`), holder, leaseUntil, now, name, holder, now); err != nil {
		return 0, false, err
	}
	// Who holds the lease comes from reading it back, not RowsAffected: MySQL counts changed rows only, and a
	// renewal within the same second changes none.
	var current string
	if err := s.db.QueryRowContext(ctx, s.rebind(`SELECT holder, watermark FROM commercial_job_state WHERE name = ?`), name).
		Scan(&current, &watermark); err != nil {
		return 0, false, err
	}
	if current != holder {
		return 0, false, nil
	}
	return watermark, true, nil
}

// saveJobWatermark stores job name's watermark, while holder holds its lease.
func (s *Store) saveJobWatermark(ctx context.Context, name, holder string, watermark int64) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`UPDATE commercial_job_state SET watermark = ?, updated_at = ? WHERE name = ? AND holder = ?`),
		watermark, time.Now().UTC(), name, holder)
	return err
}

// usageLogIDBounds returns the id of the first usage log written at or after since, and of the last one written at
// or before until; 0 when there is none.
func (s *Store) usageLogIDBounds(ctx context.Context, since, until time.Time) (first, last int64, err error) {
	if err = s.db.QueryRowContext(ctx, s.rebind(`SELECT id FROM usage_logs WHERE created_at >= ? ORDER BY created_at LIMIT 1`), since).Scan(&first); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, err
	}
	if err = s.db.QueryRowContext(ctx, s.rebind(`SELECT id FROM usage_logs WHERE created_at <= ? ORDER BY created_at DESC LIMIT 1`), until).Scan(&last); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, err
	}
	return first, last, nil
}

// unsettledUsageLogIDs lists, in id order, usage logs in (after, upTo] written since `since` that cost something,
// or have tokens and no price to charge at the fallback rate, and have no settlement.
func (s *Store) unsettledUsageLogIDs(ctx context.Context, after, upTo int64, since time.Time, limit int) ([]int, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT u.id FROM usage_logs u
		WHERE u.id > ? AND u.id <= ? AND u.created_at >= ? AND (u.total_cost > 0 OR (u.total_cost IS NULL AND u.total_tokens > 0))
		  AND NOT EXISTS (SELECT 1 FROM commercial_usage_settlements st WHERE st.usage_log_id = u.id)
		  AND NOT EXISTS (SELECT 1 FROM commercial_reconcile_failures rf WHERE rf.usage_log_id = u.id AND rf.skipped = ?)
		ORDER BY u.id LIMIT ?`), after, upTo, since, true, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int{}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// dueEstimateIDs lists pending estimates whose grace period ended by now.
func (s *Store) dueEstimateIDs(ctx context.Context, now time.Time, limit int) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT id FROM commercial_request_charges WHERE status = ? AND due_at <= ? ORDER BY id LIMIT ?`),
		chargeStatusPending, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// reconciler runs the reconcile job on an interval while this instance holds its lease.
type reconciler struct {
	svc        *Service
	holder     string
	failedRuns int
	cancel     context.CancelFunc
	done       chan struct{}
}

func newReconciler(svc *Service) *reconciler {
	return &reconciler{svc: svc, holder: uuid.NewString()}
}

func (r *reconciler) start(context.Context) error {
	if !r.svc.cfg.Enabled {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.done = cancel, make(chan struct{})
	interval := r.svc.cfg.ReconcileInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	go func() {
		defer close(r.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.runOnce(ctx)
			}
		}
	}()
	return nil
}

func (r *reconciler) stop(ctx context.Context) error {
	if r.cancel == nil {
		return nil
	}
	r.cancel()
	select {
	case <-r.done:
	case <-ctx.Done():
	}
	return nil
}

func (r *reconciler) reconcileSafely(ctx context.Context) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Error(ctx, "commercial reconcile panicked", log.Any("panic", rec))
			err = fmt.Errorf("panic: %v", rec)
		}
	}()
	return r.reconcile(ctx)
}

func (r *reconciler) runOnce(ctx context.Context) {
	err := r.reconcileSafely(ctx)
	if err == nil {
		r.failedRuns = 0
		return
	}
	if ctx.Err() != nil {
		return // shutting down
	}
	r.failedRuns++
	log.Warn(ctx, "commercial reconcile run failed", log.Int("consecutive_failures", r.failedRuns), log.Cause(err))
	if r.failedRuns >= reconcileMaxFailures {
		r.svc.alerter.Notify(ctx, "settlement_failed", "reconcile", map[string]any{"consecutive_failed_runs": r.failedRuns, "error": err.Error()})
	}
}

// reconcile charges due estimates and settles the usage logs the request path left unsettled, when this instance
// holds the job's lease.
func (r *reconciler) reconcile(ctx context.Context) error {
	s := r.svc
	batch := s.cfg.ReconcileBatch
	if batch <= 0 {
		batch = 500
	}
	window := s.cfg.ReconcileWindow
	if window <= 0 {
		window = 48 * time.Hour
	}
	interval := s.cfg.ReconcileInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	now := time.Now().UTC()
	watermark, ok, err := s.store.acquireJobLease(ctx, reconcileJob, r.holder, now, now.Add(2*interval))
	if err != nil || !ok {
		return err
	}

	// Estimates whose timer was lost, e.g. across a restart.
	due, err := s.store.dueEstimateIDs(ctx, now, batch)
	if err != nil {
		return err
	}
	for _, id := range due {
		s.chargeDueEstimate(ctx, id)
	}

	if s.entClient == nil {
		return nil
	}
	since := now.Add(-window)
	first, last, err := s.store.usageLogIDBounds(ctx, since, now.Add(-s.settlementGrace()))
	if err != nil {
		return err
	}
	cursor := max(watermark, first-1)
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return err
	}
	if !rs.EnforceBilling || last <= cursor {
		return s.store.saveJobWatermark(ctx, reconcileJob, r.holder, max(cursor, last, watermark))
	}

	next, blocked := cursor, false
	var gaveUp []int
	var gaveUpErr error
	defer func() {
		if len(gaveUp) > 0 {
			r.svc.alerter.Notify(ctx, "settlement_failed", "reconcile", map[string]any{
				"usage_log_ids": gaveUp, "count": len(gaveUp), "failures": reconcileMaxFailures, "error": gaveUpErr.Error(),
			})
		}
	}()
	for range reconcileMaxPages {
		ids, err := s.store.unsettledUsageLogIDs(ctx, cursor, last, since, batch)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			if !blocked {
				next = last
			}
			break
		}
		logs, err := authz.RunWithSystemBypass(ctx, "commercial-reconcile", func(bctx context.Context) ([]*ent.UsageLog, error) {
			return s.entClient.UsageLog.Query().Where(usagelog.IDIn(ids...)).All(bctx)
		})
		if err != nil {
			return err
		}
		byID := lo.KeyBy(logs, func(ul *ent.UsageLog) int { return ul.ID })
		for _, id := range ids {
			done := true
			if ul := byID[id]; ul != nil {
				var err error
				if done, err = r.settle(ctx, ul); err != nil {
					gaveUp, gaveUpErr = append(gaveUp, id), err
				}
			}
			if !done {
				blocked = true
			} else if !blocked {
				next = int64(id)
			}
			cursor = int64(id)
		}
		if len(ids) < batch {
			if !blocked {
				next = last
			}
			break
		}
	}
	return s.store.saveJobWatermark(ctx, reconcileJob, r.holder, next)
}

// settle settles one usage log; done is false when it failed and should be retried, true once it settled or its
// failures ran out, when it returns the last error for the caller to alert. A currency misconfiguration fails every
// usage log alike and alerts itself, so it holds them until fixed instead of using up their failures.
func (r *reconciler) settle(ctx context.Context, ul *ent.UsageLog) (done bool, gaveUp error) {
	err := r.svc.settleUsageLog(ctx, ul)
	if err == nil {
		if clrErr := r.svc.store.clearReconcileFailure(ctx, ul.ID); clrErr != nil {
			log.Warn(ctx, "clear commercial reconcile failure failed", log.Int("usage_log_id", ul.ID), log.Cause(clrErr))
		}
		return true, nil
	}
	if errors.Is(err, ErrUnsupportedCurrency) || ctx.Err() != nil {
		return false, nil //nolint:nilerr // hold row until currency config is fixed or context resumes
	}
	_, skipped, recErr := r.svc.store.recordReconcileFailure(ctx, ul.ID, err.Error(), time.Now())
	if recErr != nil {
		log.Warn(ctx, "record commercial reconcile failure failed", log.Int("usage_log_id", ul.ID), log.Cause(recErr))
		return false, nil //nolint:nilerr // keep row pending until failure count can be recorded
	}
	if !skipped {
		return false, nil
	}
	log.Error(ctx, "commercial reconcile gave up on a usage log", log.Int("usage_log_id", ul.ID), log.Cause(err))
	return true, err
}
