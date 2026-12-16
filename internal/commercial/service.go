// 职责: 定义商业化 Service 的依赖、构造函数与通用错误，以及停机时等后台任务（订单任务、估算扣费定时器）跑完再关库；各领域业务分布在 service_*.go。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/reservation.go
//   internal/commercial/ratelimit.go
//   internal/commercial/secretbox.go
//   internal/commercial/fx_module.go
// 注意事项:
//   商业库在 provideCommercialStore 里注册 OnStop 关闭；background.stop 由之后的 fx.Invoke 注册，按 fx 逆序先执行，
//   所以后台任务不会碰到已关闭的库。停机时没到期的估算留给下次启动的对账任务补扣。

package commercial

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/server/biz"
)

var (
	ErrForbidden    = errors.New("permission denied")
	ErrInvalidInput = errors.New("invalid input")
)

type Service struct {
	cfg            Config
	store          *Store
	reservations   ReservationStore
	rateLimiter    RateLimiter
	entClient      *ent.Client
	authService    *biz.AuthService
	projectService *biz.ProjectService
	systemService  *biz.SystemService
	publicURL      string
	secrets        *SecretBox
	alerter        *Alerter

	settingsMu     sync.RWMutex
	cachedSettings *RuntimeSettings
	settingsLoaded time.Time

	ownerCacheMu sync.RWMutex
	ownerCache   map[int]cachedOwner

	wsMu     sync.Mutex
	activeWS map[int]map[string]context.CancelFunc

	pricing pricingState  // billing: route prices and the system currency (pricing.go)
	acct    accountsState // accounts work stream: background mail, session revocation cache

	background drain // order jobs and estimate timers, which must end before the database closes
}

// drain lets background work start until stop, then waits, within stop's context, for the work running to end.
type drain struct {
	mu      sync.Mutex
	stopped bool
	running sync.WaitGroup
}

// enter reports whether work may start; when it may, leave must follow once it ends.
func (d *drain) enter() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped {
		return false
	}
	d.running.Add(1)
	return true
}

func (d *drain) leave() { d.running.Done() }

// stop is an fx OnStop hook.
func (d *drain) stop(ctx context.Context) error {
	d.mu.Lock()
	d.stopped = true
	d.mu.Unlock()
	done := make(chan struct{})
	go func() {
		d.running.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return nil
}

func NewService(
	cfg Config,
	store *Store,
	reservations ReservationStore,
	entClient *ent.Client,
	authService *biz.AuthService,
	projectService *biz.ProjectService,
	systemService *biz.SystemService,
	publicURL string,
) *Service {
	if reservations == nil {
		reservations = NewMemoryReservationStore()
	}
	s := &Service{
		cfg:            cfg,
		store:          store,
		reservations:   reservations,
		rateLimiter:    NewMemoryRateLimiter(),
		entClient:      entClient,
		authService:    authService,
		projectService: projectService,
		systemService:  systemService,
		publicURL:      strings.TrimRight(strings.TrimSpace(publicURL), "/"),
		secrets:        NewSecretBox(cfg.SecretKey),
		ownerCache:     make(map[int]cachedOwner),
	}
	s.alerter = NewAlerter(s.alertSettings)
	return s
}

func (s *Service) Store() *Store { return s.store }

func (s *Service) Reservations() ReservationStore { return s.reservations }

// Secrets encrypts and decrypts secrets stored in commercial_* tables.
func (s *Service) Secrets() *SecretBox { return s.secrets }

// Alerter sends operational alerts to the log and the configured alert webhook.
func (s *Service) Alerter() *Alerter { return s.alerter }

// SetRateLimiter replaces the default in-memory rate limiter (e.g., with RedisRateLimiter).
func (s *Service) SetRateLimiter(rl RateLimiter) {
	if rl != nil {
		s.rateLimiter = rl
	}
}
