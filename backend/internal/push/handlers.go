package push

import (
	"net/http"
	"strings"

	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
)

// Handlers — HTTP-часть реестра устройств. Приложение присылает токен после
// входа и после обновления токена провайдером, отзывает при выходе.
type Handlers struct {
	svc *Service
}

func NewHandlers(svc *Service) *Handlers { return &Handlers{svc: svc} }

type registerRequest struct {
	Token       string `json:"token"`
	Provider    string `json:"provider"`
	Platform    string `json:"platform"`
	AppVersion  string `json:"app_version"`
	DeviceModel string `json:"device_model"`
}

// POST /devices — привязать токен к текущему пользователю.
func (h *Handlers) Register(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[registerRequest](r)
	if err != nil {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	token := strings.TrimSpace(req.Token)
	// Токен FCM — 150–200 символов base64url; заведомо мусор не пускаем.
	if len(token) < 16 || len(token) > 4096 {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	if strings.ContainsAny(token, " \n\r\t") {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	err = h.svc.store.Register(
		r.Context(), session.UserID,
		normalizeProvider(req.Provider), normalizePlatform(req.Platform),
		token, truncate(req.AppVersion, 32), truncate(req.DeviceModel, 64),
	)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DELETE /devices/{token} — отозвать токен при выходе из аккаунта.
func (h *Handlers) Unregister(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	token := strings.TrimSpace(r.PathValue("token"))
	if token == "" {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	if err := h.svc.store.Unregister(r.Context(), session.UserID, token); err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
