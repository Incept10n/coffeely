package owners

import (
	"net/http"
	"strings"
	"time"

	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
	"github.com/Incept10n/coffeely/backend/internal/superadmin"
)

// Handlers — публичные заявка/приглашение и админские действия онбординга.
type Handlers struct {
	svc     *Service
	limiter *superadmin.Limiter
}

func NewHandlers(svc *Service) *Handlers {
	// Публичная форма без авторизации: ограничиваем число заявок с одного IP.
	return &Handlers{svc: svc, limiter: superadmin.NewLimiter(10, time.Hour)}
}

// POST /owner-applications — публичная форма «Оставить заявку» для кофеен.
func (h *Handlers) SubmitApplication(w http.ResponseWriter, r *http.Request) {
	ip := httpx.ClientIP(r)
	if !h.limiter.Allowed(ip) {
		httpx.WriteError(w, httpx.NewError(http.StatusTooManyRequests, "too_many_requests",
			"слишком много заявок — попробуйте позже"))
		return
	}
	in, err := httpx.ReadJSON[ApplicationInput](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	app, err := h.svc.SubmitApplication(r.Context(), in, ip, r.UserAgent())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	h.limiter.Fail(ip)
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"id":     app.ID,
		"status": app.Status,
	})
}

// GET /owners/invite/{token} — проверка приглашения до задания пароля.
func (h *Handlers) InviteInfo(w http.ResponseWriter, r *http.Request) {
	info, err := h.svc.InviteInfo(r.Context(), r.PathValue("token"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, info)
}

type acceptInviteRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

type acceptInviteResponse struct {
	User   auth.User      `json:"user"`
	Tokens auth.TokenPair `json:"tokens"`
}

// POST /owners/invite/accept — владелец задаёт пароль по приглашению.
func (h *Handlers) AcceptInvite(w http.ResponseWriter, r *http.Request) {
	req, err := httpx.ReadJSON[acceptInviteRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	user, pair, err := h.svc.AcceptInvite(r.Context(), req.Token, req.Password)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, acceptInviteResponse{User: user, Tokens: pair})
}

/* ------------------- Внутренняя админка (X-Admin-Secret) ------------------- */

// GET /internal/admin/owner-applications — список заявок на подключение.
func (h *Handlers) AdminListApplications(w http.ResponseWriter, r *http.Request) {
	apps, err := h.svc.ListApplications(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"applications": apps})
}

type contractRequest struct {
	ContractConcluded bool `json:"contract_concluded"`
}

// POST /internal/admin/owner-applications/{id}/invite — создать владельца по
// заявке и отправить приглашение (только после заключения договора).
func (h *Handlers) AdminInviteFromApplication(w http.ResponseWriter, r *http.Request) {
	req, err := httpx.ReadJSON[contractRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if !req.ContractConcluded {
		httpx.WriteError(w, ErrContractNotConcluded)
		return
	}
	res, err := h.svc.CreateOwnerFromApplication(r.Context(), r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, res)
}

type rejectApplicationRequest struct {
	Note string `json:"note"`
}

// POST /internal/admin/owner-applications/{id}/reject — отклонить заявку.
func (h *Handlers) AdminRejectApplication(w http.ResponseWriter, r *http.Request) {
	req, err := httpx.ReadJSON[rejectApplicationRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	app, err := h.svc.RejectApplication(r.Context(), r.PathValue("id"), req.Note)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, app)
}

type createOwnerRequest struct {
	Email             string `json:"email"`
	BrandName         string `json:"brand_name"`
	ContractConcluded bool   `json:"contract_concluded"`
}

// POST /internal/admin/owners — создать владельца вручную (без заявки) и
// отправить одноразовое приглашение.
func (h *Handlers) AdminCreateOwner(w http.ResponseWriter, r *http.Request) {
	req, err := httpx.ReadJSON[createOwnerRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if !req.ContractConcluded {
		httpx.WriteError(w, ErrContractNotConcluded)
		return
	}
	res, err := h.svc.CreateOwner(r.Context(), req.Email, req.BrandName)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, res)
}

// POST /internal/admin/owners/{id}/invite — повторно отправить приглашение
// владельцу, который ещё не активировал кабинет.
func (h *Handlers) AdminResendInvite(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	res, err := h.svc.ResendInvite(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
