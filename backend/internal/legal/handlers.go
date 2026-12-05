package legal

import (
	"net/http"
	"strings"

	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
)

// Handlers — публичные документы и акцепт их версий.
type Handlers struct {
	store *Store
}

func NewHandlers(store *Store) *Handlers { return &Handlers{store: store} }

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
		if err := h.store.Accept(r.Context(), session.UserID, doc.Kind, doc.Version,
			doc.Revision, httpx.ClientIP(r), r.UserAgent()); err != nil {
			httpx.WriteError(w, err)
			return
		}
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
