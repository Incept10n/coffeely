package admin

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
	"github.com/Incept10n/coffeely/backend/internal/securebox"
	"github.com/Incept10n/coffeely/backend/internal/shifts"
)

// Handlers — эндпоинты кабинета владельца.
type Handlers struct {
	store   *Store
	box     *securebox.Box
	shifts  *shifts.Store
	details BillingDetails
}

func NewHandlers(store *Store, box *securebox.Box, shiftStore *shifts.Store, details BillingDetails) *Handlers {
	return &Handlers{store: store, box: box, shifts: shiftStore, details: details}
}

// RequireOwner — authenticate + роль owner. Админка существует только на сайте:
// клиент и бариста сюда не допускаются (403), неаутентифицированные — 401.
func (h *Handlers) RequireOwner(authenticate func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			session, ok := auth.FromContext(r.Context())
			if !ok {
				httpx.WriteError(w, httpx.ErrUnauthorized)
				return
			}
			if session.Role != "owner" {
				httpx.WriteError(w, httpx.ErrForbidden)
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}

var hmRe = regexp.MustCompile(`^([01]?\d|2[0-3]):[0-5]\d$`)

type menuItemReq struct {
	Title       string     `json:"title"`
	PriceMinor  int64      `json:"price_minor"`
	PrepSeconds int        `json:"prep_seconds"`
	Addons      []addonReq `json:"addons"`
}

type addonReq struct {
	Title       string `json:"title"`
	PriceMinor  int64  `json:"price_minor"`
	PrepSeconds int    `json:"prep_seconds"`
}

type breakReq struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// validBreaks — каждый перерыв в формате HH:MM и заканчивается позже начала.
func validBreaks(breaks []breakReq) bool {
	for _, b := range breaks {
		if !hmRe.MatchString(b.Start) || !hmRe.MatchString(b.End) || hmToMinutes(b.End) <= hmToMinutes(b.Start) {
			return false
		}
	}
	return true
}

func hmToMinutes(hm string) int {
	parts := strings.SplitN(hm, ":", 2)
	if len(parts) != 2 {
		return 0
	}
	h, _ := strconv.Atoi(parts[0])
	m, _ := strconv.Atoi(parts[1])
	return h*60 + m
}

// validCoords: координаты либо обе пустые (точка без карты), либо обе заданы
// и в допустимых диапазонах. Одну половину пары принимать нельзя.
func validCoords(lat, lng *float64) bool {
	if lat == nil && lng == nil {
		return true
	}
	if lat == nil || lng == nil {
		return false
	}
	return *lat >= -90 && *lat <= 90 && *lng >= -180 && *lng <= 180
}

type createPointRequest struct {
	Title            string        `json:"title"`
	Address          string        `json:"address"`
	Lat              *float64      `json:"lat"`
	Lng              *float64      `json:"lng"`
	WindowMinutes    int           `json:"window_minutes"`
	MaxPerWindow     int           `json:"max_orders_per_window"`
	WorkStart        string        `json:"work_start"` // HH:MM
	WorkEnd          string        `json:"work_end"`   // HH:MM
	Breaks           []breakReq    `json:"breaks"`
	AcceptETAMinutes *int          `json:"accept_eta_minutes"`
	Menu             []menuItemReq `json:"menu"`
}

// POST /admin/points — создать точку (+ необязательное меню).
func (h *Handlers) CreatePoint(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[createPointRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	req.Address = strings.TrimSpace(req.Address)
	// Адрес и пин обязательны: именно их проверяет модератор, прежде чем точка
	// попадёт в приложение. Без них заявку физически нечем подтвердить.
	if req.Address == "" {
		httpx.WriteError(w, ErrBadAddress)
		return
	}
	if req.Lat == nil || req.Lng == nil {
		httpx.WriteError(w, ErrBadCoords)
		return
	}
	// Окно и лимит заказов на окно — внутренние параметры движка ёмкости:
	// владелец их не настраивает (в форме их нет), берём дефолты соло-режима.
	if req.WindowMinutes == 0 {
		req.WindowMinutes = 5
	}
	if req.MaxPerWindow == 0 {
		req.MaxPerWindow = 3
	}
	acceptETA := 5
	if req.AcceptETAMinutes != nil {
		acceptETA = *req.AcceptETAMinutes
	}
	if req.Title == "" || req.WindowMinutes <= 0 || req.WindowMinutes > 60 ||
		req.MaxPerWindow <= 0 || req.MaxPerWindow > 100 ||
		!hmRe.MatchString(req.WorkStart) || !hmRe.MatchString(req.WorkEnd) ||
		acceptETA < 0 || acceptETA > 180 || !validBreaks(req.Breaks) {
		httpx.WriteError(w, ErrBadCapacity)
		return
	}
	if !validCoords(req.Lat, req.Lng) {
		httpx.WriteError(w, ErrBadCoords)
		return
	}
	cap, err := json.Marshal(map[string]any{
		"window_minutes":        req.WindowMinutes,
		"max_orders_per_window": req.MaxPerWindow,
		"work_start":            req.WorkStart,
		"work_end":              req.WorkEnd,
		"breaks":                req.Breaks,
		"accept_eta_minutes":    acceptETA,
	})
	if err != nil {
		httpx.WriteError(w, ErrBadCapacity)
		return
	}
	menu := make([]MenuItem, 0, len(req.Menu))
	for _, mi := range req.Menu {
		if strings.TrimSpace(mi.Title) == "" || mi.PriceMinor <= 0 || mi.PrepSeconds <= 0 {
			httpx.WriteError(w, httpx.ErrBadRequest)
			return
		}
		addons := make([]Addon, 0, len(mi.Addons))
		for _, a := range mi.Addons {
			a.Title = strings.TrimSpace(a.Title)
			if a.Title == "" || a.PriceMinor < 0 || a.PrepSeconds < 0 {
				httpx.WriteError(w, httpx.ErrBadRequest)
				return
			}
			addons = append(addons, Addon{Title: a.Title, PriceMinor: a.PriceMinor, PrepSeconds: a.PrepSeconds})
		}
		menu = append(menu, MenuItem{
			Title:       strings.TrimSpace(mi.Title),
			PriceMinor:  mi.PriceMinor,
			PrepSeconds: mi.PrepSeconds,
			Addons:      addons,
		})
	}

	point, err := h.store.CreatePoint(r.Context(), session.UserID, req.Title, req.Address, req.Lat, req.Lng, cap, menu)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, point)
}

// GET /admin/analytics?days=30 — аналитика своих точек для кабинета владельца.
func (h *Handlers) Analytics(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	days := 30
	if q := strings.TrimSpace(r.URL.Query().Get("days")); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > 365 {
			httpx.WriteError(w, httpx.ErrBadRequest)
			return
		}
		days = n
	}
	data, err := h.store.OwnerAnalytics(r.Context(), session.UserID, days, time.Now())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, data)
}

// GET /admin/points — точки владельца.
func (h *Handlers) ListPoints(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	points, err := h.store.ListPoints(r.Context(), session.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"points": points})
}

type updateProfileRequest struct {
	BrandName     *string `json:"brand_name"`
	CancelEnabled *bool   `json:"cancel_enabled"`
}

// GET /admin/profile — настройки владельца (название кофейни).
func (h *Handlers) Profile(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	profile, err := h.store.Profile(r.Context(), session.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, profile)
}

// PATCH /admin/profile — сохранить название кофейни и/или разрешение баристе
// отменять заказы. Точки сохраняют свои названия: бренд один на кабинет,
// у точек — витринные имена.
func (h *Handlers) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[updateProfileRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if req.BrandName == nil && req.CancelEnabled == nil {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	patch := ProfilePatch{CancelEnabled: req.CancelEnabled}
	if req.BrandName != nil {
		brand := strings.TrimSpace(*req.BrandName)
		if len([]rune(brand)) > 80 {
			httpx.WriteError(w, httpx.ErrBadRequest)
			return
		}
		patch.BrandName = &brand
	}
	profile, err := h.store.UpdateProfile(r.Context(), session.UserID, patch)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, profile)
}

type updatePointRequest struct {
	Title              *string     `json:"title"`
	Address            *string     `json:"address"`
	Lat                *float64    `json:"lat"`
	Lng                *float64    `json:"lng"`
	IsActive           *bool       `json:"is_active"`
	WindowMinutes      *int        `json:"window_minutes"`
	MaxOrdersPerWindow *int        `json:"max_orders_per_window"`
	WorkStart          *string     `json:"work_start"`
	WorkEnd            *string     `json:"work_end"`
	Breaks             *[]breakReq `json:"breaks"`
	AcceptETAMinutes   *int        `json:"accept_eta_minutes"`
}

// PATCH /admin/points/{id} — изменить информацию о точке.
func (h *Handlers) UpdatePoint(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[updatePointRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if !validCoords(req.Lat, req.Lng) {
		httpx.WriteError(w, ErrBadCoords)
		return
	}
	patch := PointPatch{
		IsActive:           req.IsActive,
		WindowMinutes:      req.WindowMinutes,
		MaxOrdersPerWindow: req.MaxOrdersPerWindow,
	}
	if req.Lat != nil && req.Lng != nil {
		patch.Lat = req.Lat
		patch.Lng = req.Lng
	}
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if title == "" {
			httpx.WriteError(w, httpx.ErrBadRequest)
			return
		}
		patch.Title = &title
	}
	if req.Address != nil {
		address := strings.TrimSpace(*req.Address)
		if address == "" {
			httpx.WriteError(w, ErrBadAddress)
			return
		}
		patch.Address = &address
	}
	if req.WorkStart != nil {
		if !hmRe.MatchString(*req.WorkStart) {
			httpx.WriteError(w, ErrBadCapacity)
			return
		}
		patch.WorkStart = req.WorkStart
	}
	if req.WorkEnd != nil {
		if !hmRe.MatchString(*req.WorkEnd) {
			httpx.WriteError(w, ErrBadCapacity)
			return
		}
		patch.WorkEnd = req.WorkEnd
	}
	if req.WindowMinutes != nil && (*req.WindowMinutes <= 0 || *req.WindowMinutes > 60) {
		httpx.WriteError(w, ErrBadCapacity)
		return
	}
	if req.MaxOrdersPerWindow != nil && (*req.MaxOrdersPerWindow <= 0 || *req.MaxOrdersPerWindow > 100) {
		httpx.WriteError(w, ErrBadCapacity)
		return
	}
	if req.Breaks != nil {
		if !validBreaks(*req.Breaks) {
			httpx.WriteError(w, ErrBadCapacity)
			return
		}
		breaks := make([]Break, 0, len(*req.Breaks))
		for _, b := range *req.Breaks {
			breaks = append(breaks, Break{Start: b.Start, End: b.End})
		}
		patch.Breaks = &breaks
	}
	if req.AcceptETAMinutes != nil {
		if *req.AcceptETAMinutes < 0 || *req.AcceptETAMinutes > 180 {
			httpx.WriteError(w, ErrBadCapacity)
			return
		}
		patch.AcceptETAMinutes = req.AcceptETAMinutes
	}

	point, err := h.store.UpdatePoint(r.Context(), session.UserID, r.PathValue("id"), patch)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, point)
}

// POST /admin/points/{id}/resubmit — повторно отправить отклонённую точку.
func (h *Handlers) ResubmitPoint(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	point, err := h.store.ResubmitPoint(r.Context(), session.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, point)
}

// DELETE /admin/points/{id} — мягко удалить точку. История заказов остаётся
// в аналитике, но точка исчезает из кабинета, приложения и карты.
func (h *Handlers) DeletePoint(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	if err := h.store.DeletePoint(r.Context(), session.UserID, r.PathValue("id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GET /admin/points/{id}/menu — меню точки (включая скрытые позиции и добавки).
func (h *Handlers) ListMenu(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	items, err := h.store.ListMenu(r.Context(), session.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// POST /admin/points/{id}/menu — добавить позицию в меню точки.
func (h *Handlers) CreateMenuItem(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[menuItemReq](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || req.PriceMinor <= 0 || req.PrepSeconds <= 0 {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	item, err := h.store.CreateMenuItem(r.Context(), session.UserID, r.PathValue("id"),
		req.Title, req.PriceMinor, req.PrepSeconds)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, item)
}

type updateMenuItemRequest struct {
	Title       *string `json:"title"`
	PriceMinor  *int64  `json:"price_minor"`
	PrepSeconds *int    `json:"prep_seconds"`
	IsAvailable *bool   `json:"is_available"`
}

// PATCH /admin/menu/{id} — изменить информацию о товаре.
func (h *Handlers) UpdateMenuItem(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[updateMenuItemRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	patch := MenuItemPatch{
		PriceMinor:  req.PriceMinor,
		PrepSeconds: req.PrepSeconds,
		IsAvailable: req.IsAvailable,
	}
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if title == "" {
			httpx.WriteError(w, httpx.ErrBadRequest)
			return
		}
		patch.Title = &title
	}
	if req.PriceMinor != nil && *req.PriceMinor <= 0 {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	if req.PrepSeconds != nil && *req.PrepSeconds <= 0 {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	item, err := h.store.UpdateMenuItem(r.Context(), session.UserID, r.PathValue("id"), patch)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}

// POST /admin/menu/{id}/addons — добавить добавку к конкретному товару.
func (h *Handlers) CreateAddon(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[addonReq](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || req.PriceMinor < 0 || req.PrepSeconds < 0 {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	addon, err := h.store.CreateAddon(r.Context(), session.UserID, r.PathValue("id"),
		req.Title, req.PriceMinor, req.PrepSeconds)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, addon)
}

type updateAddonRequest struct {
	Title       *string `json:"title"`
	PriceMinor  *int64  `json:"price_minor"`
	PrepSeconds *int    `json:"prep_seconds"`
	IsAvailable *bool   `json:"is_available"`
}

// PATCH /admin/addons/{id} — изменить добавку.
func (h *Handlers) UpdateAddon(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[updateAddonRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	patch := AddonPatch{
		PriceMinor:  req.PriceMinor,
		PrepSeconds: req.PrepSeconds,
		IsAvailable: req.IsAvailable,
	}
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if title == "" {
			httpx.WriteError(w, httpx.ErrBadRequest)
			return
		}
		patch.Title = &title
	}
	if req.PriceMinor != nil && *req.PriceMinor < 0 {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	if req.PrepSeconds != nil && *req.PrepSeconds < 0 {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	addon, err := h.store.UpdateAddon(r.Context(), session.UserID, r.PathValue("id"), patch)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, addon)
}

// DELETE /admin/addons/{id} — убрать добавку из меню товара.
func (h *Handlers) DeleteAddon(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	if err := h.store.DeleteAddon(r.Context(), session.UserID, r.PathValue("id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type createBaristaRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	PointID  string `json:"point_id"`
}

// POST /admin/baristas — создать рабочий аккаунт баристы на точку владельца.
func (h *Handlers) CreateBarista(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[createBaristaRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	if req.Email == "" || len(req.Password) < 8 {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	// point_id необязателен: точки задаются графиком смен. Если старый
	// клиент всё же прислал точку, проверяем владение и создаём запасную
	// привязку barista_points.
	if req.PointID != "" {
		owned, err := h.store.PointOwnedBy(r.Context(), session.UserID, req.PointID)
		if err != nil {
			httpx.WriteError(w, err)
			return
		}
		if !owned {
			httpx.WriteError(w, ErrForeignPoint)
			return
		}
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	enc, err := h.box.Encrypt(req.Password)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	barista, err := h.store.CreateBarista(r.Context(), session.UserID, req.Email, hash, enc, req.PointID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	barista.Password = req.Password
	httpx.WriteJSON(w, http.StatusCreated, barista)
}

// GET /admin/baristas — рабочие аккаунты всех точек владельца.
func (h *Handlers) ListBaristas(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	list, err := h.store.ListBaristas(r.Context(), session.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	for i := range list {
		h.decryptPassword(&list[i])
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"baristas": list})
}

type updateBaristaRequest struct {
	Email    *string `json:"email"`
	Password *string `json:"password"`
	PointID  *string `json:"point_id"`
}

// PATCH /admin/baristas/{id} — редактирование рабочего аккаунта: email,
// пароль и точка. Владелец может только своих бариста.
func (h *Handlers) UpdateBarista(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[updateBaristaRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	patch := BaristaPatch{}
	if req.Email != nil {
		email := strings.TrimSpace(strings.ToLower(*req.Email))
		if email == "" {
			httpx.WriteError(w, httpx.ErrBadRequest)
			return
		}
		patch.Email = &email
	}
	if req.Password != nil {
		if len(*req.Password) < 8 {
			httpx.WriteError(w, httpx.ErrBadRequest)
			return
		}
		hash, err := auth.HashPassword(*req.Password)
		if err != nil {
			httpx.WriteError(w, err)
			return
		}
		enc, err := h.box.Encrypt(*req.Password)
		if err != nil {
			httpx.WriteError(w, err)
			return
		}
		patch.PasswordHash, patch.PasswordEnc = &hash, enc
	}
	if req.PointID != nil {
		if *req.PointID == "" {
			httpx.WriteError(w, httpx.ErrBadRequest)
			return
		}
		owned, err := h.store.PointOwnedBy(r.Context(), session.UserID, *req.PointID)
		if err != nil {
			httpx.WriteError(w, err)
			return
		}
		if !owned {
			httpx.WriteError(w, ErrForeignPoint)
			return
		}
		patch.PointID = req.PointID
	}

	barista, err := h.store.UpdateBarista(r.Context(), session.UserID, r.PathValue("id"), patch)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	h.decryptPassword(&barista)
	if req.Password != nil {
		barista.Password = *req.Password
	}
	httpx.WriteJSON(w, http.StatusOK, barista)
}

// decryptPassword заполняет Password из обратимой копии; сбой расшифровки
// (старый ключ, битые данные) не ломает список — пароль просто пустой.
func (h *Handlers) decryptPassword(b *Barista) {
	if len(b.PasswordEnc) == 0 {
		return
	}
	if pw, err := h.box.Decrypt(b.PasswordEnc); err == nil {
		b.Password = pw
	}
}

// GET /admin/baristas/{id}/shifts?from=YYYY-MM-DD&to=YYYY-MM-DD — график
// баристы за месяц. График — единственное место, где задаётся, на какой
// точке бариста работает в конкретный день.
func (h *Handlers) ListShifts(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	list, err := h.shifts.ListForOwner(r.Context(), session.UserID, r.PathValue("id"),
		r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"shifts": list})
}

type createShiftRequest struct {
	PointID  string `json:"point_id"`
	WorkDate string `json:"work_date"`
	StartsAt string `json:"starts_at"`
	EndsAt   string `json:"ends_at"`
}

// POST /admin/baristas/{id}/shifts — добавить смену в график.
func (h *Handlers) CreateShift(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req, err := httpx.ReadJSON[createShiftRequest](r)
	if err != nil {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	shift, err := h.shifts.Create(r.Context(), session.UserID, r.PathValue("id"),
		req.PointID, req.WorkDate, req.StartsAt, req.EndsAt)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, shift)
}

// DELETE /admin/shifts/{id} — убрать смену из графика.
func (h *Handlers) DeleteShift(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	if err := h.shifts.Delete(r.Context(), session.UserID, r.PathValue("id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
