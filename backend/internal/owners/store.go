// Package owners — закрытый онбординг владельцев кофеен: публичная заявка,
// создание аккаунта суперадмином после проверки и заключения договора,
// одноразовое приглашение (ссылка с TTL), по которой владелец сам задаёт
// пароль. Публичной регистрации владельца больше нет.
package owners

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
)

var (
	ErrApplicationNotFound  = httpx.NewError(404, "application_not_found", "заявка не найдена")
	ErrApplicationNotNew    = httpx.NewError(409, "application_processed", "заявка уже обработана")
	ErrInviteNotFound       = httpx.NewError(404, "invite_not_found", "приглашение не найдено")
	ErrInviteUsed           = httpx.NewError(410, "invite_used", "приглашение уже использовано — войдите в кабинет")
	ErrInviteExpired        = httpx.NewError(410, "invite_expired", "срок действия приглашения истёк — запросите новое у администратора")
	ErrInviteRevoked        = httpx.NewError(410, "invite_revoked", "приглашение отозвано — запросите новое у администратора")
	ErrOwnerActivated       = httpx.NewError(409, "owner_already_activated", "владелец уже активировал кабинет")
	ErrEmailTaken           = httpx.NewError(409, "email_taken", "email уже зарегистрирован — укажите другой email")
	ErrEmailTakenOwner      = httpx.NewError(409, "email_taken_owner", "этот email уже принадлежит владельцу — войдите в кабинет или укажите другой email")
	ErrEmailTakenOther      = httpx.NewError(409, "email_taken_other", "email уже зарегистрирован в сервисе — укажите другой email")
	ErrOwnerNotFound        = httpx.NewError(404, "owner_not_found", "владелец не найден")
	ErrContractNotConcluded = httpx.NewError(400, "contract_not_concluded", "подтвердите, что договор заключён")
)

// Application — заявка кофейни с публичной формы «Оставить заявку».
type Application struct {
	ID                  string `json:"id"`
	BrandName           string `json:"brand_name"`
	City                string `json:"city"`
	ContactName         string `json:"contact_name"`
	Email               string `json:"email"`
	LegalStatus         string `json:"legal_status"`
	INN                 string `json:"inn"`
	Status              string `json:"status"`
	AdminNote           string `json:"admin_note,omitempty"`
	OwnerID             string `json:"owner_id,omitempty"`
	ContractConfirmedAt string `json:"contract_confirmed_at,omitempty"`
	ProcessedAt         string `json:"processed_at,omitempty"`
	CreatedAt           string `json:"created_at"`
}

// Invite — одноразовое приглашение владельца.
type Invite struct {
	ID        string
	UserID    string
	Email     string
	Role      string
	ExpiresAt time.Time
	Used      bool
	Revoked   bool
}

// CreateOwnerParams — создание владельца и первого приглашения.
type CreateOwnerParams struct {
	Email         string
	BrandName     string
	ApplicationID string // необязательно: взять email/бренд из заявки и закрыть её
	TokenHash     string
	ExpiresAt     time.Time
}

// CreatedOwner — результат создания аккаунта владельца.
type CreatedOwner struct {
	ID            string
	Email         string
	BrandName     string
	ApplicationID string
}

type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

const applicationColumns = `
	id, brand_name, city, contact_name, email::text,
	legal_status, inn, status, admin_note, COALESCE(owner_id::text, ''),
	COALESCE(contract_confirmed_at::text, ''), COALESCE(processed_at::text, ''),
	created_at::text`

func scanApplication(row pgx.Row) (Application, error) {
	var a Application
	err := row.Scan(&a.ID, &a.BrandName, &a.City, &a.ContactName,
		&a.Email, &a.LegalStatus, &a.INN, &a.Status, &a.AdminNote,
		&a.OwnerID, &a.ContractConfirmedAt, &a.ProcessedAt, &a.CreatedAt)
	return a, err
}

// InsertApplication сохраняет заявку с IP/User-Agent и временем согласия на
// обработку ПД (доказательство согласия на момент отправки формы).
func (s *Store) InsertApplication(ctx context.Context, a Application, ip, userAgent string) (Application, error) {
	err := s.pool.QueryRow(ctx, `
		INSERT INTO owner_applications
			(brand_name, city, contact_name, email, legal_status, inn, ip, user_agent)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, status, created_at::text`,
		a.BrandName, a.City, a.ContactName, a.Email,
		a.LegalStatus, a.INN, ip, userAgent,
	).Scan(&a.ID, &a.Status, &a.CreatedAt)
	if err != nil {
		return Application{}, fmt.Errorf("owners: insert application: %w", err)
	}
	return a, nil
}

func (s *Store) ApplicationByID(ctx context.Context, id string) (Application, error) {
	a, err := scanApplication(s.pool.QueryRow(ctx, `
		SELECT `+applicationColumns+` FROM owner_applications WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Application{}, ErrApplicationNotFound
	}
	if err != nil {
		return Application{}, fmt.Errorf("owners: application by id: %w", err)
	}
	return a, nil
}

// ListApplications — все заявки, новые сверху.
func (s *Store) ListApplications(ctx context.Context) ([]Application, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+applicationColumns+`
		FROM owner_applications
		ORDER BY (status = 'new') DESC, created_at DESC
		LIMIT 500`)
	if err != nil {
		return nil, fmt.Errorf("owners: list applications: %w", err)
	}
	defer rows.Close()
	out := []Application{}
	for rows.Next() {
		a, err := scanApplication(rows)
		if err != nil {
			return nil, fmt.Errorf("owners: scan application: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// RejectApplication — отклонить новую заявку с заметкой.
func (s *Store) RejectApplication(ctx context.Context, id, note string) (Application, error) {
	a, err := scanApplication(s.pool.QueryRow(ctx, `
		UPDATE owner_applications
		SET status = 'rejected', admin_note = $2, processed_at = now(), updated_at = now()
		WHERE id = $1 AND status = 'new'
		RETURNING `+applicationColumns, id, note))
	if errors.Is(err, pgx.ErrNoRows) {
		if _, getErr := s.ApplicationByID(ctx, id); getErr != nil {
			return Application{}, getErr
		}
		return Application{}, ErrApplicationNotNew
	}
	if err != nil {
		return Application{}, fmt.Errorf("owners: reject application: %w", err)
	}
	return a, nil
}

// CreateOwnerWithInvite — одной транзакцией создаёт владельца (без пароля,
// до активации приглашения), первое приглашение и, если пришла заявка,
// переводит её в invited. Email/бренд для заявки берутся из самой заявки.
func (s *Store) CreateOwnerWithInvite(ctx context.Context, p CreateOwnerParams) (CreatedOwner, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CreatedOwner{}, fmt.Errorf("owners: create tx: %w", err)
	}
	defer tx.Rollback(ctx)

	email, brand := p.Email, p.BrandName
	if p.ApplicationID != "" {
		var appEmail, appBrand, status string
		err := tx.QueryRow(ctx, `
			SELECT email::text, brand_name, status
			FROM owner_applications WHERE id = $1 FOR UPDATE`, p.ApplicationID,
		).Scan(&appEmail, &appBrand, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return CreatedOwner{}, ErrApplicationNotFound
		}
		if err != nil {
			return CreatedOwner{}, fmt.Errorf("owners: load application: %w", err)
		}
		if status != "new" {
			return CreatedOwner{}, ErrApplicationNotNew
		}
		email, brand = appEmail, appBrand
	}

	// Email уже занят? Говорим, кем именно: владелец входит в кабинет,
	// клиенту/баристе нужен другой email.
	var existingRole string
	switch err := tx.QueryRow(ctx, `SELECT role::text FROM users WHERE email = $1`, email).Scan(&existingRole); {
	case err == nil:
		if existingRole == "owner" {
			return CreatedOwner{}, ErrEmailTakenOwner
		}
		return CreatedOwner{}, ErrEmailTakenOther
	case !errors.Is(err, pgx.ErrNoRows):
		return CreatedOwner{}, fmt.Errorf("owners: check existing email: %w", err)
	}

	var ownerID string
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, role, password_hash, brand_name)
		VALUES ($1, 'owner', NULL, $2)
		RETURNING id`, email, brand).Scan(&ownerID)
	if err != nil {
		if isUniqueViolation(err) {
			return CreatedOwner{}, ErrEmailTaken
		}
		return CreatedOwner{}, fmt.Errorf("owners: create owner: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO owner_invites (user_id, token_hash, expires_at)
		VALUES ($1, $2, $3)`, ownerID, p.TokenHash, p.ExpiresAt); err != nil {
		return CreatedOwner{}, fmt.Errorf("owners: insert invite: %w", err)
	}

	if p.ApplicationID != "" {
		if _, err := tx.Exec(ctx, `
			UPDATE owner_applications
			SET status = 'invited', owner_id = $2, contract_confirmed_at = now(),
			    processed_at = now(), updated_at = now()
			WHERE id = $1`, p.ApplicationID, ownerID); err != nil {
			return CreatedOwner{}, fmt.Errorf("owners: close application: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return CreatedOwner{}, fmt.Errorf("owners: create commit: %w", err)
	}
	return CreatedOwner{ID: ownerID, Email: email, BrandName: brand, ApplicationID: p.ApplicationID}, nil
}

// CreateInviteForUser — новое приглашение существующему владельцу, который ещё
// не активировал кабинет (нет пароля). Предыдущие активные приглашения
// отзываются. Возвращает email владельца.
func (s *Store) CreateInviteForUser(ctx context.Context, userID, tokenHash string, expiresAt time.Time) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("owners: invite tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var email, role string
	var hasPassword bool
	err = tx.QueryRow(ctx, `
		SELECT email::text, role::text, password_hash IS NOT NULL
		FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&email, &role, &hasPassword)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && role != "owner") {
		return "", ErrOwnerNotFound
	}
	if err != nil {
		return "", fmt.Errorf("owners: load owner: %w", err)
	}
	if hasPassword {
		return "", ErrOwnerActivated
	}

	if _, err := tx.Exec(ctx, `
		UPDATE owner_invites SET revoked_at = now()
		WHERE user_id = $1 AND used_at IS NULL AND revoked_at IS NULL`, userID); err != nil {
		return "", fmt.Errorf("owners: revoke old invites: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO owner_invites (user_id, token_hash, expires_at)
		VALUES ($1, $2, $3)`, userID, tokenHash, expiresAt); err != nil {
		return "", fmt.Errorf("owners: insert invite: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("owners: invite commit: %w", err)
	}
	return email, nil
}

// InviteByHash — приглашение по SHA-256 токена (открытый токен в БД не лежит).
func (s *Store) InviteByHash(ctx context.Context, tokenHash string) (Invite, error) {
	var inv Invite
	err := s.pool.QueryRow(ctx, `
		SELECT i.id, i.user_id, i.expires_at, i.used_at IS NOT NULL, i.revoked_at IS NOT NULL,
		       u.email::text, u.role::text
		FROM owner_invites i
		JOIN users u ON u.id = i.user_id
		WHERE i.token_hash = $1`, tokenHash,
	).Scan(&inv.ID, &inv.UserID, &inv.ExpiresAt, &inv.Used, &inv.Revoked, &inv.Email, &inv.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return Invite{}, ErrInviteNotFound
	}
	if err != nil {
		return Invite{}, fmt.Errorf("owners: invite by hash: %w", err)
	}
	return inv, nil
}

// AcceptInvite — атомарно проверяет приглашение, ставит пароль владельцу,
// подтверждает email и закрывает приглашение. Возвращает пользователя.
func (s *Store) AcceptInvite(ctx context.Context, tokenHash, passwordHash string, now time.Time) (auth.User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return auth.User{}, fmt.Errorf("owners: accept tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var inv Invite
	err = tx.QueryRow(ctx, `
		SELECT i.id, i.user_id, i.expires_at, i.used_at IS NOT NULL, i.revoked_at IS NOT NULL,
		       u.email::text, u.role::text
		FROM owner_invites i
		JOIN users u ON u.id = i.user_id
		WHERE i.token_hash = $1
		FOR UPDATE OF i`, tokenHash,
	).Scan(&inv.ID, &inv.UserID, &inv.ExpiresAt, &inv.Used, &inv.Revoked, &inv.Email, &inv.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.User{}, ErrInviteNotFound
	}
	if err != nil {
		return auth.User{}, fmt.Errorf("owners: accept load invite: %w", err)
	}
	if inv.Role != "owner" {
		return auth.User{}, ErrInviteNotFound
	}
	if inv.Used {
		return auth.User{}, ErrInviteUsed
	}
	if inv.Revoked {
		return auth.User{}, ErrInviteRevoked
	}
	if !inv.ExpiresAt.After(now) {
		return auth.User{}, ErrInviteExpired
	}

	if _, err := tx.Exec(ctx, `
		UPDATE users
		SET password_hash = $2, email_verified_at = COALESCE(email_verified_at, now())
		WHERE id = $1`, inv.UserID, passwordHash); err != nil {
		return auth.User{}, fmt.Errorf("owners: set password: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE owner_invites SET used_at = now() WHERE id = $1`, inv.ID); err != nil {
		return auth.User{}, fmt.Errorf("owners: close invite: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE owner_invites SET revoked_at = now()
		WHERE user_id = $1 AND used_at IS NULL AND revoked_at IS NULL`, inv.UserID); err != nil {
		return auth.User{}, fmt.Errorf("owners: revoke sibling invites: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return auth.User{}, fmt.Errorf("owners: accept commit: %w", err)
	}
	return auth.User{ID: inv.UserID, Email: inv.Email, Role: "owner"}, nil
}
