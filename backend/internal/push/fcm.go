package push

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// FCM HTTP v1. Старый server key отключён Google, поэтому авторизация —
// OAuth2 по сервисному аккаунту: JWT (RS256) → access_token → messages:send.
// Клиент маленький намеренно: firebase-admin-go тянет Firestore, gRPC и полсотни
// зависимостей ради одного POST.

const (
	fcmScope        = "https://www.googleapis.com/auth/firebase.messaging"
	fcmDefaultToken = "https://oauth2.googleapis.com/token"
)

var errDeadToken = errors.New("push: токен устройства мёртв")

type serviceAccount struct {
	ProjectID    string `json:"project_id"`
	PrivateKey   string `json:"private_key"`
	PrivateKeyID string `json:"private_key_id"`
	ClientEmail  string `json:"client_email"`
	TokenURI     string `json:"token_uri"`
}

type fcmSender struct {
	projectID   string
	clientEmail string
	keyID       string
	key         *rsa.PrivateKey
	tokenURI    string
	// endpoint — адрес messages:send; в тестах подменяется httptest-сервером.
	endpoint string
	client   *http.Client

	mu      sync.Mutex
	access  string
	expires time.Time

	now func() time.Time
}

// NewFCM читает JSON сервисного аккаунта и проверяет, что ключ пригоден.
func NewFCM(projectID, credentialsFile string) (Sender, error) {
	raw, err := os.ReadFile(credentialsFile)
	if err != nil {
		return nil, fmt.Errorf("push: чтение сервисного аккаунта: %w", err)
	}
	var sa serviceAccount
	if err := json.Unmarshal(raw, &sa); err != nil {
		return nil, fmt.Errorf("push: разбор сервисного аккаунта: %w", err)
	}
	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return nil, errors.New("push: private_key сервисного аккаунта не PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("push: разбор private_key: %w", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("push: private_key сервисного аккаунта не RSA")
	}
	if sa.ClientEmail == "" {
		return nil, errors.New("push: в сервисном аккаунте нет client_email")
	}
	if projectID == "" {
		projectID = sa.ProjectID
	}
	if projectID == "" {
		return nil, errors.New("push: не задан FCM_PROJECT_ID и нет project_id в аккаунте")
	}
	tokenURI := sa.TokenURI
	if tokenURI == "" {
		tokenURI = fcmDefaultToken
	}
	return &fcmSender{
		projectID:   projectID,
		clientEmail: sa.ClientEmail,
		keyID:       sa.PrivateKeyID,
		key:         key,
		tokenURI:    tokenURI,
		endpoint:    "https://fcm.googleapis.com/v1/projects/" + projectID + "/messages:send",
		client:      &http.Client{Timeout: 10 * time.Second},
		now:         time.Now,
	}, nil
}

func (s *fcmSender) Provider() string { return ProviderFCM }

// Send отправляет по токенам последовательно (FCM v1 — один запрос на токен).
// Ошибки не прерывают пачку: одно мёртвое устройство не должно глушить
// уведомление остальным.
func (s *fcmSender) Send(ctx context.Context, tokens []string, msg Message) ([]string, error) {
	var dead []string
	var errs []error
	for _, token := range tokens {
		if err := s.sendOne(ctx, token, msg); err != nil {
			if errors.Is(err, errDeadToken) {
				dead = append(dead, token)
				continue
			}
			errs = append(errs, err)
		}
	}
	return dead, errors.Join(errs...)
}

func (s *fcmSender) sendOne(ctx context.Context, token string, msg Message) error {
	payload := s.body(token, msg)
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("push: marshal fcm: %w", err)
	}

	for attempt := 0; attempt < 2; attempt++ {
		access, err := s.token(ctx)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("push: fcm request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("Content-Type", "application/json")

		resp, err := s.client.Do(req)
		if err != nil {
			return fmt.Errorf("push: fcm send: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		resp.Body.Close()

		switch {
		case resp.StatusCode == http.StatusOK:
			return nil
		case resp.StatusCode == http.StatusUnauthorized && attempt == 0:
			// Токен мог протухнуть между проверкой и запросом — обновляем.
			s.invalidate()
			continue
		}

		code, status, message := parseFCMError(body)
		if isDeadToken(code, status, message) {
			return errDeadToken
		}
		return fmt.Errorf("push: fcm %d %s: %s", resp.StatusCode, status, message)
	}
	return errors.New("push: fcm: не удалось авторизоваться")
}

func (s *fcmSender) body(token string, msg Message) map[string]any {
	ttl := msg.TTL
	if ttl <= 0 {
		ttl = defaultTTL
	}
	notification := map[string]any{
		"title": msg.Title,
		"body":  msg.Body,
	}
	// Маленькая иконка обязана быть одноцветной; без неё Android показывает
	// белый квадрат вместо статусной иконки.
	notification["icon"] = "ic_notification"
	notification["channel_id"] = "orders"
	notification["tag"] = msg.Tag

	data := make(map[string]string, len(msg.Data))
	for k, v := range msg.Data {
		data[k] = v
	}

	return map[string]any{
		"message": map[string]any{
			"token":        token,
			"notification": map[string]any{"title": msg.Title, "body": msg.Body},
			"data":         data,
			"android": map[string]any{
				"priority":     "HIGH",
				"ttl":          fmt.Sprintf("%ds", int(ttl.Seconds())),
				"collapse_key": collapseKey(msg.Tag),
				"notification": notification,
			},
		},
	}
}

// collapseKey — новые уведомления по тому же заказу заменяют старые, а не
// выстраиваются стопкой. FCM допускает не больше 4 разных ключей на устройство,
// поэтому ключ короткий и с префиксом.
func collapseKey(tag string) string {
	key := "c_" + tag
	if len(key) > 64 {
		key = key[:64]
	}
	return key
}

// token — access_token из сервисного аккаунта, с кэшем до истечения.
func (s *fcmSender) token(ctx context.Context) (string, error) {
	s.mu.Lock()
	if s.access != "" && s.now().Before(s.expires.Add(-time.Minute)) {
		access := s.access
		s.mu.Unlock()
		return access, nil
	}
	s.mu.Unlock()

	assertion, err := s.assertion()
	if err != nil {
		return "", err
	}

	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("push: token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("push: token exchange: %w", err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("push: token exchange %d: %s", resp.StatusCode, truncate(string(body), 300))
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("push: token exchange json: %w", err)
	}
	if out.AccessToken == "" {
		return "", errors.New("push: пустой access_token")
	}
	ttl := time.Duration(out.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}

	s.mu.Lock()
	s.access = out.AccessToken
	s.expires = s.now().Add(ttl)
	s.mu.Unlock()
	return out.AccessToken, nil
}

func (s *fcmSender) invalidate() {
	s.mu.Lock()
	s.access = ""
	s.expires = time.Time{}
	s.mu.Unlock()
}

// assertion — подписанный JWT сервисного аккаунта.
func (s *fcmSender) assertion() (string, error) {
	now := s.now()
	claims := jwt.MapClaims{
		"iss":   s.clientEmail,
		"scope": fcmScope,
		"aud":   s.tokenURI,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	if s.keyID != "" {
		token.Header["kid"] = s.keyID
	}
	signed, err := token.SignedString(s.key)
	if err != nil {
		return "", fmt.Errorf("push: подпись assertion: %w", err)
	}
	return signed, nil
}

func parseFCMError(body []byte) (code int, status, message string) {
	var out struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
			Details []struct {
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, "", truncate(string(body), 200)
	}
	for _, d := range out.Error.Details {
		if d.ErrorCode != "" {
			status = d.ErrorCode
			break
		}
	}
	if status == "" {
		status = out.Error.Status
	}
	return out.Error.Code, status, out.Error.Message
}

// isDeadToken — провайдер уверен, что токена больше нет: приложение удалено
// или токен перевыпущен. Повторять бессмысленно, запись надо отозвать.
func isDeadToken(code int, status, message string) bool {
	switch status {
	case "UNREGISTERED", "NOT_FOUND":
		return true
	case "INVALID_ARGUMENT":
		// FCM отвечает INVALID_ARGUMENT и на битый payload — отличаем по тексту.
		return strings.Contains(strings.ToLower(message), "registration token") ||
			strings.Contains(strings.ToLower(message), "not a valid")
	}
	return code == http.StatusNotFound
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
