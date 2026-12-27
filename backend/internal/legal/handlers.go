package legal

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
)

// Handlers — публичные документы и акцепт их версий.
type Handlers struct {
	store *Store
	mail  Mailer // nil — почта не настроена (dev), письма-подтверждения не шлём
	log   *slog.Logger
}

func NewHandlers(store *Store, mail Mailer) *Handlers {
	return &Handlers{store: store, mail: mail, log: slog.Default()}
}

var errDocumentNotFound = httpx.NewError(404, "document_not_found", "документ не найден")

// GET /legal/documents — список текущих редакций без текстов.
func (h *Handlers) Documents(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"documents": All()})
}

// GET /legal/documents/{kind} — полный текст документа.
func (h *Handlers) Document(w http.ResponseWriter, r *http.Request) {
	doc, ok := ByKind(r.PathValue("kind"))
	if !ok {
		httpx.WriteError(w, errDocumentNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, doc)
}

// AcceptedDoc — принятая пользователем версия документа.
type AcceptedDoc struct {
	Kind       string `json:"kind"`
	Version    string `json:"version"`
	AcceptedAt string `json:"accepted_at,omitempty"`
}

// StatusResponse — что пользователь уже принял и что нужно принять перед
// продолжением работы. pending непустой — интерфейс показывает блокирующий
// запрос на акцепт.
type StatusResponse struct {
	Role      string        `json:"role"`
	Documents []Document    `json:"documents"`
	Pending   []Document    `json:"pending"`
	Accepted  []AcceptedDoc `json:"accepted"`
}

// GET /legal/acceptance — статус акцепта для текущего пользователя.
func (h *Handlers) AcceptanceStatus(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	status, err := h.status(r, session.UserID, session.Role)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

type acceptItem struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
}

type acceptRequest struct {
	// Documents можно не передавать: тогда принимаются все текущие документы
	// роли (используется после регистрации с уже проставленным чекбоксом).
	Documents []acceptItem `json:"documents"`
}

// POST /legal/acceptance — зафиксировать акцепт версий.
func (h *Handlers) Accept(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[acceptRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}

	items := req.Documents
	if len(items) == 0 {
		for _, doc := range AppliesToRole(session.Role) {
			items = append(items, acceptItem{Kind: doc.Kind, Version: doc.Version})
		}
	}
	inputs := make([]AcceptInput, 0, len(items))
	for _, item := range items {
		doc, found := ByKind(strings.TrimSpace(item.Kind))
		if !found || !ApplicableKind(session.Role, doc.Kind) {
			httpx.WriteError(w, httpx.NewError(400, "document_not_applicable", "документ не относится к вашей роли"))
			return
		}
		if strings.TrimSpace(item.Version) != doc.Version {
			httpx.WriteError(w, httpx.NewError(409, "document_version_changed",
				"документ обновился — откройте актуальную редакцию и примите её"))
			return
		}
		inputs = append(inputs, AcceptInput{
			Kind:        doc.Kind,
			Title:       doc.Title,
			Version:     doc.Version,
			Revision:    doc.Revision,
			SHA256:      doc.SHA256,
			PublishedAt: doc.PublishedAt,
		})
	}
	email, err := h.store.UserEmail(r.Context(), session.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	// Акцепт и письмо-подтверждение (через outbox) фиксируются одной
	// транзакцией; письмо уходит и при первом акцепте, и при повторном —
	// после обновления любой редакции, включая политику ПД.
	inserted, err := h.store.AcceptMany(r.Context(), session.UserID, email,
		httpx.ClientIP(r), r.UserAgent(), inputs, h.mail != nil)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if inserted > 0 {
		h.log.Info("legal: acceptance recorded", "user_id", session.UserID, "documents", inserted,
			"email_confirmation", h.mail != nil)
	}

	status, err := h.status(r, session.UserID, session.Role)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

func (h *Handlers) status(r *http.Request, userID, role string) (StatusResponse, error) {
	accepted, err := h.store.Accepted(r.Context(), userID)
	if err != nil {
		return StatusResponse{}, err
	}
	resp := StatusResponse{
		Role:      role,
		Documents: AppliesToRole(role),
		Pending:   make([]Document, 0),
		Accepted:  make([]AcceptedDoc, 0),
	}
	for _, doc := range resp.Documents {
		version, ok := accepted[doc.Kind]
		if !ok || version.Version != doc.Version || version.Revision != doc.Revision {
			resp.Pending = append(resp.Pending, doc)
			continue
		}
		at := ""
		if t, ok, err := h.store.AcceptedAt(r.Context(), userID, doc.Kind, doc.Version, doc.Revision); err != nil {
			return StatusResponse{}, err
		} else if ok {
			at = t.UTC().Format("2006-01-02T15:04:05Z")
		}
		resp.Accepted = append(resp.Accepted, AcceptedDoc{
			Kind: doc.Kind, Version: doc.Version, AcceptedAt: at,
		})
	}
	return resp, nil
}
