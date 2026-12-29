// Package server — сборка HTTP-сервера coffeely: health-пробы и все домены.
package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Incept10n/coffeely/backend/internal/admin"
	"github.com/Incept10n/coffeely/backend/internal/appversion"
	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/billing"
	"github.com/Incept10n/coffeely/backend/internal/breaks"
	"github.com/Incept10n/coffeely/backend/internal/config"
	"github.com/Incept10n/coffeely/backend/internal/email"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
	"github.com/Incept10n/coffeely/backend/internal/legal"
	"github.com/Incept10n/coffeely/backend/internal/orders"
	"github.com/Incept10n/coffeely/backend/internal/owners"
	"github.com/Incept10n/coffeely/backend/internal/points"
	"github.com/Incept10n/coffeely/backend/internal/push"
	"github.com/Incept10n/coffeely/backend/internal/shifts"
	"github.com/Incept10n/coffeely/backend/internal/superadmin"
)

// New собирает mux со всеми маршрутами; каждый запрос пишется в stdout.
func New(pool *pgxpool.Pool, cfg config.Config) http.Handler {
	return NewApp(pool, cfg).Handler
}

// App — сервер вместе с фоновыми петлями. Handler отдаётся в net/http, Run
// поднимает воркер push-очереди, сканер дедлайнов и LISTEN для realtime.
type App struct {
	Handler http.Handler
	Push    *push.Service
	Bus     *orders.Bus
	// Notify — письма-напоминания об оплате. nil, если почта не настроена.
	Notify *billing.Notifier
	// LegalMail — очередь писем-подтверждений акцепта документов. nil, если
	// почта не настроена.
	LegalMail *legal.MailQueue
	pool      *pgxpool.Pool
}

// NewApp собирает приложение; почтовый отправитель выбирается по конфигу.
func NewApp(pool *pgxpool.Pool, cfg config.Config) *App {
	var mailer auth.CodeSender
	if cfg.MailPassword != "" {
		mailer = email.NewEWS(cfg)
	}
	return NewAppWithMailer(pool, cfg, mailer)
}

// NewWithMailer — совместимость для тестов: тот же сервер без фоновых петель.
func NewWithMailer(pool *pgxpool.Pool, cfg config.Config, mailer auth.CodeSender) http.Handler {
	return NewAppWithMailer(pool, cfg, mailer).Handler
}

// NewAppWithMailer — вариант с явным отправителем писем (тесты с фейковой почтой).
func NewAppWithMailer(pool *pgxpool.Pool, cfg config.Config, mailer auth.CodeSender) *App {
	return newApp(pool, cfg, mailer, nil)
}

// NewAppWithSenders — тот же сервер, но с подставными провайдерами уведомлений
// (e2e-тесты push: без Google и без сети).
func NewAppWithSenders(pool *pgxpool.Pool, cfg config.Config, mailer auth.CodeSender, senders []push.Sender) *App {
	return newApp(pool, cfg, mailer, senders)
}

func newApp(pool *pgxpool.Pool, cfg config.Config, mailer auth.CodeSender, senders []push.Sender) *App {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok","service":"coffeely-backend"}`))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		pingCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		w.Header().Set("Content-Type", "application/json")
		if err := pool.Ping(pingCtx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unready","db":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ready","db":true}`))
	})

	// Аутентификация (веха M2)
	authStore := auth.NewStore(pool)
	authService := auth.NewService(authStore, cfg, mailer)
	authHandlers := auth.NewHandlers(
		authService,
		auth.NewYandex(cfg),
		cfg,
	)
	authenticate := authHandlers.Authenticate

	mux.HandleFunc("POST /auth/register", authHandlers.Register)
	mux.HandleFunc("POST /auth/verify-email", authHandlers.VerifyEmail)
	mux.HandleFunc("POST /auth/resend-verification", authHandlers.ResendVerification)
	mux.HandleFunc("POST /auth/login", authHandlers.Login)
	mux.HandleFunc("POST /auth/refresh", authHandlers.Refresh)
	mux.HandleFunc("POST /auth/logout", authHandlers.Logout)
	mux.Handle("GET /auth/me", authenticate(http.HandlerFunc(authHandlers.Me)))
	mux.HandleFunc("GET /auth/yandex/start", authHandlers.YandexStart)
	mux.HandleFunc("GET /auth/yandex/callback", authHandlers.YandexCallback)
	// Вход через Яндекс ID из мобильного приложения (LoginSDK): токен → сессия.
	mux.HandleFunc("POST /auth/yandex/token", authHandlers.YandexToken)
	mux.HandleFunc("GET /auth/providers", authHandlers.Providers)

	// Кабинет владельца на поддомене: публичной регистрации нет. Владелец
	// оставляет заявку, суперадмин создаёт аккаунт и отправляет одноразовое
	// приглашение; по нему владелец сам задаёт пароль.
	var ownersMailer owners.Mailer
	if m, ok := mailer.(owners.Mailer); ok {
		ownersMailer = m
	}
	ownersSvc := owners.NewService(owners.NewStore(pool), cfg, ownersMailer, authService)
	ownersHandlers := owners.NewHandlers(ownersSvc)
	mux.HandleFunc("POST /owner-applications", ownersHandlers.SubmitApplication)
	mux.HandleFunc("GET /owners/invite/{token}", ownersHandlers.InviteInfo)
	mux.HandleFunc("POST /owners/invite/accept", ownersHandlers.AcceptInvite)
	mux.HandleFunc("POST /owners/login", authHandlers.OwnersLogin)

	// Админка владельца: свои точки, меню и рабочие аккаунты бариста.
	// Пароли бариста хранятся только необратимым хешем (argon2id).
	shiftsStore := shifts.NewStore(pool)
	adminHandlers := admin.NewHandlers(admin.NewStore(pool), shiftsStore, admin.BillingDetails{
		Card:       cfg.BillingCard,
		CardHolder: cfg.BillingCardHolder,
		Contact:    cfg.BillingContact,
		PriceMinor: billing.PriceMinor,
	})
	ownerOnly := adminHandlers.RequireOwner(authenticate)
	mux.Handle("GET /admin/analytics", ownerOnly(http.HandlerFunc(adminHandlers.Analytics)))
	mux.Handle("POST /admin/points", ownerOnly(http.HandlerFunc(adminHandlers.CreatePoint)))
	mux.Handle("GET /admin/points", ownerOnly(http.HandlerFunc(adminHandlers.ListPoints)))
	mux.Handle("PATCH /admin/points/{id}", ownerOnly(http.HandlerFunc(adminHandlers.UpdatePoint)))
	mux.Handle("DELETE /admin/points/{id}", ownerOnly(http.HandlerFunc(adminHandlers.DeletePoint)))
	mux.Handle("POST /admin/points/{id}/resubmit", ownerOnly(http.HandlerFunc(adminHandlers.ResubmitPoint)))
	mux.Handle("GET /admin/billing", ownerOnly(http.HandlerFunc(adminHandlers.Billing)))
	mux.Handle("POST /admin/points/{id}/trial", ownerOnly(http.HandlerFunc(adminHandlers.StartTrial)))
	mux.Handle("POST /admin/points/{id}/claim-payment", ownerOnly(http.HandlerFunc(adminHandlers.ClaimPayment)))
	mux.Handle("GET /admin/points/{id}/menu", ownerOnly(http.HandlerFunc(adminHandlers.ListMenu)))
	mux.Handle("POST /admin/points/{id}/menu", ownerOnly(http.HandlerFunc(adminHandlers.CreateMenuItem)))
	mux.Handle("PATCH /admin/menu/{id}", ownerOnly(http.HandlerFunc(adminHandlers.UpdateMenuItem)))
	mux.Handle("POST /admin/menu/{id}/addons", ownerOnly(http.HandlerFunc(adminHandlers.CreateAddon)))
	mux.Handle("PATCH /admin/addons/{id}", ownerOnly(http.HandlerFunc(adminHandlers.UpdateAddon)))
	mux.Handle("DELETE /admin/addons/{id}", ownerOnly(http.HandlerFunc(adminHandlers.DeleteAddon)))
	mux.Handle("GET /admin/profile", ownerOnly(http.HandlerFunc(adminHandlers.Profile)))
	mux.Handle("PATCH /admin/profile", ownerOnly(http.HandlerFunc(adminHandlers.UpdateProfile)))
	mux.Handle("POST /admin/baristas", ownerOnly(http.HandlerFunc(adminHandlers.CreateBarista)))
	mux.Handle("GET /admin/baristas", ownerOnly(http.HandlerFunc(adminHandlers.ListBaristas)))
	mux.Handle("PATCH /admin/baristas/{id}", ownerOnly(http.HandlerFunc(adminHandlers.UpdateBarista)))
	mux.Handle("GET /admin/baristas/{id}/shifts", ownerOnly(http.HandlerFunc(adminHandlers.ListShifts)))
	mux.Handle("POST /admin/baristas/{id}/shifts", ownerOnly(http.HandlerFunc(adminHandlers.CreateShift)))
	mux.Handle("DELETE /admin/shifts/{id}", ownerOnly(http.HandlerFunc(adminHandlers.DeleteShift)))

	// Внутренняя админка создателей бизнеса: /admin на сайте, вход по общему
	// секрету ADMIN_CRM_SECRET (не путать с кабинетом владельца /admin/*).
	superHandlers := superadmin.NewHandlers(superadmin.NewStore(pool), cfg.AdminCRMSecret)
	mux.HandleFunc("POST /internal/admin/login", superHandlers.Login)
	mux.Handle("GET /internal/admin/analytics",
		superHandlers.RequireSecret(http.HandlerFunc(superHandlers.Analytics)))
	// Модерация адресов: владелец создаёт точку → pending, мы проверяем пин
	// и адрес на карте и только потом пускаем точку в приложение.
	mux.Handle("GET /internal/admin/legal-acceptances",
		superHandlers.RequireSecret(http.HandlerFunc(superHandlers.LegalAcceptances)))
	mux.Handle("GET /internal/admin/points/pending",
		superHandlers.RequireSecret(http.HandlerFunc(superHandlers.PendingPoints)))
	mux.Handle("POST /internal/admin/points/{id}/verify",
		superHandlers.RequireSecret(http.HandlerFunc(superHandlers.ReviewPoint)))
	// Биллинг: заявки «я оплатил», подтверждение, отклонение и ручная отметка.
	mux.Handle("GET /internal/admin/billing",
		superHandlers.RequireSecret(http.HandlerFunc(superHandlers.Billing)))
	mux.Handle("POST /internal/admin/payments/{id}/confirm",
		superHandlers.RequireSecret(http.HandlerFunc(superHandlers.ConfirmPayment)))
	mux.Handle("POST /internal/admin/payments/{id}/reject",
		superHandlers.RequireSecret(http.HandlerFunc(superHandlers.RejectPayment)))
	mux.Handle("POST /internal/admin/points/{id}/grant",
		superHandlers.RequireSecret(http.HandlerFunc(superHandlers.GrantPayment)))
	// Онбординг владельцев: заявки с сайта, создание владельца, приглашения.
	mux.Handle("GET /internal/admin/owner-applications",
		superHandlers.RequireSecret(http.HandlerFunc(ownersHandlers.AdminListApplications)))
	mux.Handle("POST /internal/admin/owner-applications/{id}/invite",
		superHandlers.RequireSecret(http.HandlerFunc(ownersHandlers.AdminInviteFromApplication)))
	mux.Handle("POST /internal/admin/owner-applications/{id}/reject",
		superHandlers.RequireSecret(http.HandlerFunc(ownersHandlers.AdminRejectApplication)))
	mux.Handle("POST /internal/admin/owners",
		superHandlers.RequireSecret(http.HandlerFunc(ownersHandlers.AdminCreateOwner)))
	mux.Handle("POST /internal/admin/owners/{id}/invite",
		superHandlers.RequireSecret(http.HandlerFunc(ownersHandlers.AdminResendInvite)))

	// Реестр сборок приложения: публичная проверка обновлений + регистрация
	// новых APK из CI и аварийная блокировка версии (X-Admin-Secret).
	appVersionHandlers := appversion.NewHandlers(appversion.NewStore(pool))
	mux.HandleFunc("GET /app/version", appVersionHandlers.Version)
	mux.Handle("POST /internal/admin/app-versions",
		superHandlers.RequireSecret(http.HandlerFunc(appVersionHandlers.Publish)))
	mux.Handle("PATCH /internal/admin/app-versions/{platform}/{version_code}",
		superHandlers.RequireSecret(http.HandlerFunc(appVersionHandlers.SetMandatory)))

	// Заказы, KDS-очередь, realtime (M3) + клиентский флоу (M4)
	pointsStore := points.NewStore(pool)
	breaksStore := breaks.NewStore(pool)
	pushService := buildPush(pool, cfg, senders)
	ordersHub := orders.NewBus(pool)
	ordersStore := orders.NewStore(pool, pointsStore.PlanSlot)
	// События заказа попадают в push-outbox в той же транзакции, что и смена
	// статуса: падение процесса между коммитом и отправкой уведомление не теряет.
	ordersStore.SetEventHook(pushService.NotifyOrderEvent)
	ordersHandlers := orders.NewHandlers(ordersStore, ordersHub, shiftsStore, breaksStore)
	mux.Handle("POST /orders", authenticate(http.HandlerFunc(ordersHandlers.Create)))
	mux.Handle("GET /orders", authenticate(http.HandlerFunc(ordersHandlers.List)))
	mux.Handle("GET /orders/{id}", authenticate(http.HandlerFunc(ordersHandlers.ByID)))
	mux.Handle("POST /orders/{id}/cancel", authenticate(http.HandlerFunc(ordersHandlers.CancelByClient)))
	mux.Handle("GET /barista/queue", authenticate(http.HandlerFunc(ordersHandlers.Queue)))
	mux.Handle("GET /barista/points", authenticate(http.HandlerFunc(ordersHandlers.Points)))
	mux.Handle("POST /barista/points/{id}/break", authenticate(http.HandlerFunc(ordersHandlers.StartBreak)))
	mux.Handle("DELETE /barista/points/{id}/break", authenticate(http.HandlerFunc(ordersHandlers.EndBreak)))
	mux.Handle("GET /barista/shifts", authenticate(http.HandlerFunc(ordersHandlers.Shifts)))
	mux.Handle("POST /barista/orders/{id}/status", authenticate(http.HandlerFunc(ordersHandlers.SetStatus)))
	mux.Handle("GET /barista/metrics", authenticate(http.HandlerFunc(ordersHandlers.Metrics)))
	mux.Handle("GET /ws/points/{id}", authenticate(http.HandlerFunc(ordersHandlers.PointWS)))
	mux.Handle("GET /ws/orders", authenticate(http.HandlerFunc(ordersHandlers.UserWS)))

	pointsHandlers := points.NewHandlers(pointsStore)
	mux.Handle("GET /points", authenticate(http.HandlerFunc(pointsHandlers.List)))
	mux.Handle("GET /points/{id}/menu", authenticate(http.HandlerFunc(pointsHandlers.Menu)))

	// Юридические документы: публичные тексты (сайт и приложение) + акцепт
	// версий авторизованным пользователем. Новая редакция → pending →
	// блокирующий запрос в интерфейсе до подтверждения.
	legalStore := legal.NewStore(pool)
	var legalMailer legal.Mailer
	if mail, ok := mailer.(legal.Mailer); ok {
		legalMailer = mail
	}
	legalHandlers := legal.NewHandlers(legalStore, legalMailer, cfg)
	var legalMail *legal.MailQueue
	if legalMailer != nil {
		legalMail = legal.NewMailQueue(pool, legalMailer, cfg.PublicSiteURL, cfg.OwnerSiteURL)
	}
	mux.HandleFunc("GET /legal/documents", legalHandlers.Documents)
	mux.HandleFunc("GET /legal/documents/{kind}", legalHandlers.Document)
	mux.Handle("GET /legal/acceptance", authenticate(http.HandlerFunc(legalHandlers.AcceptanceStatus)))
	mux.Handle("POST /legal/acceptance", authenticate(http.HandlerFunc(legalHandlers.Accept)))

	// Реестр push-устройств: токен приходит после входа и после его обновления
	// провайдером, отзывается при выходе из аккаунта.
	pushHandlers := push.NewHandlers(pushService)
	mux.Handle("POST /devices", authenticate(http.HandlerFunc(pushHandlers.Register)))
	mux.Handle("DELETE /devices/{token}", authenticate(http.HandlerFunc(pushHandlers.Unregister)))

	var notify *billing.Notifier
	if cfg.BillingNotify {
		// В dev почта выключена (mailer == nil) — напоминания не поднимаем.
		if mail, ok := mailer.(billing.Mailer); ok {
			notify = billing.NewNotifier(pool, mail, cfg.BillingCabinetURL)
		}
	}

	return &App{Handler: httpx.LogRequests(mux), Push: pushService, Bus: ordersHub, Notify: notify, LegalMail: legalMail, pool: pool}
}

// Run поднимает фоновые петли до отмены контекста: воркер push-очереди,
// сканер дедлайнов и LISTEN для realtime между репликами.
func (a *App) Run(ctx context.Context) {
	go a.Bus.Run(ctx)
	if a.Notify != nil {
		go a.Notify.Run(ctx)
	}
	go a.LegalMail.Run(ctx)            // nil-safe: без почты очередь не поднимается
	go legal.RunRetention(ctx, a.pool) // аккаунт жив + 3 года после последнего акцепта
	a.Push.Run(ctx)
}

// buildPush собирает FCM, если задан сервисный аккаунт. Любая проблема с
// креденшелами выключает только уведомления — API продолжает работать.
func buildPush(pool *pgxpool.Pool, cfg config.Config, senders []push.Sender) *push.Service {
	opt := push.Options{Enabled: cfg.PushEnabled || len(senders) > 0, Logger: slog.Default()}
	if len(senders) > 0 {
		// Тестовый путь: реальный провайдер не нужен.
		opt.Senders = senders
	} else if cfg.PushEnabled {
		if cfg.FCMCredentialsFile == "" {
			slog.Warn("push: FCM_CREDENTIALS_FILE не задан — уведомления выключены")
		} else if sender, err := push.NewFCM(cfg.FCMProjectID, cfg.FCMCredentialsFile); err != nil {
			slog.Error("push: FCM не инициализирован — уведомления выключены", "err", err)
		} else {
			opt.Senders = []push.Sender{sender}
		}
	}
	return push.NewWithSenders(pool, opt)
}
