package owners

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html"
	"log/slog"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/config"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
)

// Mailer — общий транспорт писем (EWS в проде, fakeMailer в тестах).
type Mailer interface {
	Send(ctx context.Context, to, subject, html string) error
}

// ApplicationInput — поля публичной формы «Оставить заявку».
type ApplicationInput struct {
	BrandName   string `json:"brand_name"`
	City        string `json:"city"`
	Address     string `json:"address"`
	ContactName string `json:"contact_name"`
	Phone       string `json:"phone"`
	Email       string `json:"email"`
	LegalStatus string `json:"legal_status"` // ip | ooo | self_employed
	INN         string `json:"inn"`
	Consent     bool   `json:"consent"`
}

// InviteResult — ответ на создание владельца/отправку приглашения.
type InviteResult struct {
	OwnerID       string `json:"owner_id"`
	Email         string `json:"email"`
	BrandName     string `json:"brand_name,omitempty"`
	ApplicationID string `json:"application_id,omitempty"`
	EmailSent     bool   `json:"email_sent"`
	ExpiresAt     string `json:"expires_at"`
}

// InviteInfo — публичная информация о приглашении (до задания пароля).
type InviteInfo struct {
	Email     string `json:"email"`
	ExpiresAt string `json:"expires_at"`
}

var (
	errConsentRequired = httpx.NewError(400, "consent_required",
		"нужно согласие на обработку персональных данных")
	errBadApplication = func(msg string) error {
		return httpx.NewError(400, "bad_application", msg)
	}
	errWeakPassword = httpx.NewError(400, "weak_password", "пароль короче 8 символов")
)

type Service struct {
	store  *Store
	cfg    config.Config
	mailer Mailer
	auth   *auth.Service
}

func NewService(store *Store, cfg config.Config, mailer Mailer, authSvc *auth.Service) *Service {
	return &Service{store: store, cfg: cfg, mailer: mailer, auth: authSvc}
}

func (s *Service) inviteTTL() time.Duration {
	if s.cfg.OwnerInviteTTL > 0 {
		return s.cfg.OwnerInviteTTL
	}
	return 72 * time.Hour
}

func (s *Service) ownerSiteURL() string {
	base := strings.TrimRight(strings.TrimSpace(s.cfg.OwnerSiteURL), "/")
	if base == "" {
		base = "https://owner.coffeely.inceptech.ru"
	}
	return base
}

// SubmitApplication валидирует и сохраняет заявку, затем (best effort)
// уведомляет администратора на почту.
func (s *Service) SubmitApplication(ctx context.Context, in ApplicationInput, ip, userAgent string) (Application, error) {
	brand := strings.TrimSpace(in.BrandName)
	city := strings.TrimSpace(in.City)
	address := strings.TrimSpace(in.Address)
	contact := strings.TrimSpace(in.ContactName)
	phone := strings.TrimSpace(in.Phone)
	email := strings.ToLower(strings.TrimSpace(in.Email))
	legal := strings.ToLower(strings.TrimSpace(in.LegalStatus))
	inn := strings.TrimSpace(in.INN)

	switch {
	case brand == "" || utf8.RuneCountInString(brand) > 200:
		return Application{}, errBadApplication("укажите название кофейни")
	case city == "" || utf8.RuneCountInString(city) > 120:
		return Application{}, errBadApplication("укажите город")
	case address == "" || utf8.RuneCountInString(address) > 300:
		return Application{}, errBadApplication("укажите адрес кофейни")
	case contact == "" || utf8.RuneCountInString(contact) > 200:
		return Application{}, errBadApplication("укажите ФИО контактного лица")
	case !validPhone(phone):
		return Application{}, errBadApplication("укажите телефон")
	}
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email || len(email) > 254 {
		return Application{}, errBadApplication("укажите корректный email")
	}
	if !validINN(legal, inn) {
		switch legal {
		case "ooo":
			return Application{}, errBadApplication("ИНН ООО — 10 цифр")
		case "ip", "self_employed":
			return Application{}, errBadApplication("ИНН ИП или самозанятого — 12 цифр")
		default:
			return Application{}, errBadApplication("укажите организационно-правовой статус: ИП, ООО или самозанятый")
		}
	}
	if !in.Consent {
		return Application{}, errConsentRequired
	}

	app, err := s.store.InsertApplication(ctx, Application{
		BrandName: brand, City: city, Address: address, ContactName: contact,
		Phone: phone, Email: email, LegalStatus: legal, INN: inn,
	}, ip, userAgent)
	if err != nil {
		return Application{}, err
	}
	s.notifyApplication(ctx, app)
	return app, nil
}

func (s *Service) ListApplications(ctx context.Context) ([]Application, error) {
	return s.store.ListApplications(ctx)
}

func (s *Service) RejectApplication(ctx context.Context, id, note string) (Application, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > 500 {
		note = string([]rune(note)[:500])
	}
	return s.store.RejectApplication(ctx, id, note)
}

// CreateOwner — создать владельца по email (без заявки) и отправить приглашение.
func (s *Service) CreateOwner(ctx context.Context, email, brandName string) (InviteResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email || len(email) > 254 {
		return InviteResult{}, errBadApplication("укажите корректный email владельца")
	}
	brandName = strings.TrimSpace(brandName)
	if utf8.RuneCountInString(brandName) > 200 {
		return InviteResult{}, errBadApplication("название кофейни слишком длинное")
	}
	token, hash, err := newInviteToken()
	if err != nil {
		return InviteResult{}, err
	}
	expires := time.Now().Add(s.inviteTTL())
	created, err := s.store.CreateOwnerWithInvite(ctx, CreateOwnerParams{
		Email: email, BrandName: brandName, TokenHash: hash, ExpiresAt: expires,
	})
	if err != nil {
		return InviteResult{}, err
	}
	return s.sendInvite(ctx, created, token, expires), nil
}

// CreateOwnerFromApplication — создать владельца из заявки (email и бренд
// берутся из неё), закрыть заявку и отправить приглашение.
func (s *Service) CreateOwnerFromApplication(ctx context.Context, applicationID string) (InviteResult, error) {
	token, hash, err := newInviteToken()
	if err != nil {
		return InviteResult{}, err
	}
	expires := time.Now().Add(s.inviteTTL())
	created, err := s.store.CreateOwnerWithInvite(ctx, CreateOwnerParams{
		ApplicationID: applicationID, TokenHash: hash, ExpiresAt: expires,
	})
	if err != nil {
		return InviteResult{}, err
	}
	return s.sendInvite(ctx, created, token, expires), nil
}

// ResendInvite — новое приглашение владельцу, который ещё не активировал кабинет.
func (s *Service) ResendInvite(ctx context.Context, userID string) (InviteResult, error) {
	token, hash, err := newInviteToken()
	if err != nil {
		return InviteResult{}, err
	}
	expires := time.Now().Add(s.inviteTTL())
	email, err := s.store.CreateInviteForUser(ctx, userID, hash, expires)
	if err != nil {
		return InviteResult{}, err
	}
	created := CreatedOwner{ID: userID, Email: email}
	return s.sendInvite(ctx, created, token, expires), nil
}

func (s *Service) sendInvite(ctx context.Context, owner CreatedOwner, token string, expires time.Time) InviteResult {
	res := InviteResult{
		OwnerID: owner.ID, Email: owner.Email, BrandName: owner.BrandName,
		ApplicationID: owner.ApplicationID, ExpiresAt: expires.UTC().Format(time.RFC3339),
	}
	if s.mailer == nil {
		return res
	}
	link := s.ownerSiteURL() + "/invite?token=" + url.QueryEscape(token)
	ttl := s.inviteTTL()
	subject := "Доступ к кабинету coffeely"
	htmlBody := renderInviteEmail(link, owner.BrandName, expires, ttl)
	if err := s.mailer.Send(ctx, owner.Email, subject, htmlBody); err != nil {
		slog.Error("owners: invite email send", "owner_id", owner.ID, "email", owner.Email, "err", err)
		return res
	}
	res.EmailSent = true
	return res
}

// InviteInfo проверяет приглашение без изменения состояния.
func (s *Service) InviteInfo(ctx context.Context, rawToken string) (InviteInfo, error) {
	inv, err := s.store.InviteByHash(ctx, hashInviteToken(strings.TrimSpace(rawToken)))
	if err != nil {
		return InviteInfo{}, err
	}
	if err := inviteState(inv, time.Now()); err != nil {
		return InviteInfo{}, err
	}
	return InviteInfo{Email: inv.Email, ExpiresAt: inv.ExpiresAt.UTC().Format(time.RFC3339)}, nil
}

// AcceptInvite — владелец задаёт пароль по приглашению; возвращает сессию.
func (s *Service) AcceptInvite(ctx context.Context, rawToken, password string) (auth.User, auth.TokenPair, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return auth.User{}, auth.TokenPair{}, ErrInviteNotFound
	}
	if len(password) < 8 {
		return auth.User{}, auth.TokenPair{}, errWeakPassword
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return auth.User{}, auth.TokenPair{}, err
	}
	user, err := s.store.AcceptInvite(ctx, hashInviteToken(rawToken), hash, time.Now())
	if err != nil {
		return auth.User{}, auth.TokenPair{}, err
	}
	if s.auth == nil {
		return user, auth.TokenPair{}, fmt.Errorf("owners: auth service не настроен")
	}
	pair, err := s.auth.IssuePairForUser(ctx, user)
	if err != nil {
		return auth.User{}, auth.TokenPair{}, err
	}
	return user, pair, nil
}

func inviteState(inv Invite, now time.Time) error {
	switch {
	case inv.Used:
		return ErrInviteUsed
	case inv.Revoked:
		return ErrInviteRevoked
	case !inv.ExpiresAt.After(now):
		return ErrInviteExpired
	}
	return nil
}

func (s *Service) notifyApplication(ctx context.Context, app Application) {
	if s.mailer == nil {
		return
	}
	to := strings.TrimSpace(s.cfg.BillingContact)
	if to == "" {
		to = "coffeely@inceptech.ru"
	}
	subject := "Новая заявка на подключение кофейни — " + app.BrandName
	if err := s.mailer.Send(ctx, to, subject, renderApplicationEmail(app)); err != nil {
		slog.Error("owners: application notification send", "application_id", app.ID, "err", err)
	}
}

func newInviteToken() (token, hash string, err error) {
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("owners: invite token: %w", err)
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	return token, hashInviteToken(token), nil
}

func hashInviteToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func validPhone(phone string) bool {
	digits := 0
	for _, r := range phone {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	return digits >= 10 && digits <= 15 && utf8.RuneCountInString(phone) <= 40
}

func validINN(legal, inn string) bool {
	want := 0
	switch legal {
	case "ooo":
		want = 10
	case "ip", "self_employed":
		want = 12
	default:
		return false
	}
	if len(inn) != want {
		return false
	}
	for _, r := range inn {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func legalStatusLabel(code string) string {
	switch code {
	case "ip":
		return "ИП"
	case "ooo":
		return "ООО"
	case "self_employed":
		return "самозанятый"
	default:
		return code
	}
}

func renderInviteEmail(link, brand string, expires time.Time, ttl time.Duration) string {
	msk := time.FixedZone("МСК", 3*3600)
	until := expires.In(msk).Format("02.01.2006 15:04")
	hours := int(ttl.Hours())
	if hours <= 0 {
		hours = 72
	}
	brandLine := ""
	if strings.TrimSpace(brand) != "" {
		brandLine = fmt.Sprintf(`<p style="margin:0 0 12px;font-size:15px">Кофейня: <strong>%s</strong></p>`, html.EscapeString(brand))
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="ru"><body style="margin:0;padding:24px;background:#f6f1e7;font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif;color:#2b1d14">
  <div style="max-width:480px;margin:0 auto;background:#fffaf2;border-radius:16px;padding:28px">
    <p style="margin:0 0 8px;font-size:22px;font-weight:700">coffeely</p>
    <p style="margin:0 0 20px;font-size:14px;color:#6b5a4c">кофе к точному времени готовности</p>
    <p style="margin:0 0 12px;font-size:15px">Договор заключён — кабинет владельца готов к активации.</p>
    %s
    <p style="margin:0 0 16px;font-size:15px">Чтобы войти, задайте пароль по одноразовой ссылке:</p>
    <p style="margin:0 0 20px"><a href="%s" style="display:inline-block;background:#2b1d14;color:#fffaf2;text-decoration:none;padding:12px 20px;border-radius:10px;font-weight:600">Задать пароль и войти</a></p>
    <p style="margin:0 0 8px;font-size:13px;color:#6b5a4c">Ссылка одноразовая, действует %d ч. (до %s по МСК). Если кнопка не открывается, скопируйте адрес в браузер:<br><span style="word-break:break-all">%s</span></p>
    <p style="margin:0;font-size:13px;color:#6b5a4c">Если вы не ожидали это письмо, просто проигнорируйте его.</p>
  </div>
</body></html>`, brandLine, html.EscapeString(link), hours, until, html.EscapeString(link))
}

func renderApplicationEmail(a Application) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="ru"><body style="margin:0;padding:24px;background:#f6f1e7;font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif;color:#2b1d14">
  <div style="max-width:560px;margin:0 auto;background:#fffaf2;border-radius:16px;padding:28px">
    <p style="margin:0 0 16px;font-size:18px;font-weight:700">Новая заявка владельца кофейни</p>
    <p style="margin:0 0 6px"><strong>Кофейня:</strong> %s</p>
    <p style="margin:0 0 6px"><strong>Город:</strong> %s</p>
    <p style="margin:0 0 6px"><strong>Адрес:</strong> %s</p>
    <p style="margin:0 0 6px"><strong>Контакт:</strong> %s</p>
    <p style="margin:0 0 6px"><strong>Телефон:</strong> %s</p>
    <p style="margin:0 0 6px"><strong>Email:</strong> %s</p>
    <p style="margin:0 0 6px"><strong>Статус:</strong> %s, ИНН %s</p>
    <p style="margin:16px 0 0;font-size:13px;color:#6b5a4c">Проверьте заявку во внутренней админке /admin и создайте владельца после проверки и заключения договора.</p>
  </div>
</body></html>`,
		html.EscapeString(a.BrandName), html.EscapeString(a.City), html.EscapeString(a.Address),
		html.EscapeString(a.ContactName), html.EscapeString(a.Phone), html.EscapeString(a.Email),
		html.EscapeString(legalStatusLabel(a.LegalStatus)), html.EscapeString(a.INN))
}
