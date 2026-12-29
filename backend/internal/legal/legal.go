// Package legal — публичные юридические документы и акцепт их версий.
//
// Тексты лежат рядом в docs/*.md и встроены в бинарник: сайт и приложение
// получают один и тот же источник, а CI не зависит от внешних файлов. При
// изменении документа нужно поднять Version — пользователи увидят запрос на
// повторный акцепт (см. docs/legal.md).
package legal

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"strings"
)

// Document — опубликованная редакция юридического документа.
type Document struct {
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Version  string `json:"version"`
	Revision string `json:"revision"`
	// SHA256 — полный SHA-256 текста ровно в том виде, в котором он отдаётся
	// клиенту (ContentMD). Revision — короткий хеш для отслеживания изменений
	// и совместимости с уже принятыми редакциями; доказательство — SHA256.
	SHA256      string   `json:"sha256"`
	PublishedAt string   `json:"published_at"`
	AppliesTo   []string `json:"applies_to"`
	ContentMD   string   `json:"content_md,omitempty"`
}

//go:embed docs/offer-guests.md
var offerGuestsMD string

//go:embed docs/offer-owners.md
var offerOwnersMD string

//go:embed docs/privacy.md
var privacyMD string

// servedText — текст документа ровно в том виде, в котором его получает
// клиент через API. Его хеш и есть доказательство «что именно было показано».
func servedText(content string) string {
	return strings.TrimSpace(content) + "\n"
}

// revision — короткий хеш текста (legacy-формат, 16 hex). Даже если версию
// забыли поднять, изменение текста меняет revision, и пользователи снова
// видят запрос на акцепт. Считать по нему нельзя: он только для сверки версий.
func revision(content string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return hex.EncodeToString(sum[:])[:16]
}

// sha256Hex — полный SHA-256 текста, отдаваемого клиенту.
func sha256Hex(content string) string {
	sum := sha256.Sum256([]byte(servedText(content)))
	return hex.EncodeToString(sum[:])
}

// catalog — единственный список текущих редакций. Порядок важен: в нём
// документы показываются пользователю в интерфейсе.
var catalog = []Document{
	{
		Kind:        "offer-guests",
		Title:       "Публичная оферта для клиентов",
		Version:     "1.4",
		Revision:    revision(offerGuestsMD),
		SHA256:      sha256Hex(offerGuestsMD),
		PublishedAt: "2026-12-27",
		AppliesTo:   []string{"client", "barista"},
		ContentMD:   servedText(offerGuestsMD),
	},
	{
		Kind:        "offer-owners",
		Title:       "Оферта для владельцев (договор)",
		Version:     "1.3",
		Revision:    revision(offerOwnersMD),
		SHA256:      sha256Hex(offerOwnersMD),
		PublishedAt: "2026-12-29",
		AppliesTo:   []string{"owner"},
		ContentMD:   servedText(offerOwnersMD),
	},
	{
		Kind:        "privacy",
		Title:       "Политика обработки персональных данных",
		Version:     "2.1",
		Revision:    revision(privacyMD),
		SHA256:      sha256Hex(privacyMD),
		PublishedAt: "2026-12-29",
		AppliesTo:   []string{"client", "barista", "owner"},
		ContentMD:   servedText(privacyMD),
	},
}

// OwnerOnly — документ показывается только владельцу после входа (в кабинете):
// оферта для владельцев не публикуется на сайте как публичная страница.
func OwnerOnly(kind string) bool { return kind == "offer-owners" }

// All возвращает текущие документы без текстов — для списков и навигации.
func All() []Document {
	out := make([]Document, 0, len(catalog))
	for _, d := range catalog {
		d.ContentMD = ""
		out = append(out, d)
	}
	return out
}

// ByKind отдаёт документ с полным текстом.
func ByKind(kind string) (Document, bool) {
	for _, d := range catalog {
		if d.Kind == kind {
			return d, true
		}
	}
	return Document{}, false
}

// AppliesToRole — документы, актуальные для роли. Гость и бариста принимают
// оферту для гостей (бариста работает в том же приложении) и политику ПД;
// владелец — оферту для владельцев и политику ПД.
func AppliesToRole(role string) []Document {
	out := make([]Document, 0, len(catalog))
	for _, d := range catalog {
		for _, r := range d.AppliesTo {
			if r == role {
				// В статусе акцепта текст не нужен: приложение открывает
				// документ отдельным запросом /legal/documents/{kind}.
				d.ContentMD = ""
				out = append(out, d)
				break
			}
		}
	}
	return out
}

// ApplicableKind сообщает, входит ли документ в набор роли.
func ApplicableKind(role, kind string) bool {
	for _, d := range AppliesToRole(role) {
		if d.Kind == kind {
			return true
		}
	}
	return false
}
