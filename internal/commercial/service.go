// 职责: 定义商业化 Service 的依赖、构造函数与通用错误；各领域业务分布在 service_*.go。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/reservation.go
//   internal/commercial/ratelimit.go
//   internal/commercial/secretbox.go
//   internal/commercial/fx_module.go

package commercial

import (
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

	pricing pricingState  // billing: route prices and the system currency (pricing.go)
	acct    accountsState // accounts work stream: background mail, session revocation cache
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

func (s *Service) StartupConfig() Config { return s.cfg }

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
