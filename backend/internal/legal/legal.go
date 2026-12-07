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
	Kind        string   `json:"kind"`
	Title       string   `json:"title"`
	Version     string   `json:"version"`
	Revision    string   `json:"revision"`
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

// revision — короткий хеш текста. Даже если версию забыли поднять, изменение
// текста меняет revision, и пользователи снова видят запрос на акцепт.
func revision(content string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return hex.EncodeToString(sum[:])[:16]
}

// catalog — единственный список текущих редакций. Порядок важен: в нём
// документы показываются пользователю в интерфейсе.
var catalog = []Document{
	{
		Kind:        "offer-guests",
		Title:       "Публичная оферта для гостей",
		Version:     "1.1",
		Revision:    revision(offerGuestsMD),
		PublishedAt: "2026-12-02",
		AppliesTo:   []string{"client", "barista"},
		ContentMD:   strings.TrimSpace(offerGuestsMD) + "\n",
	},
	{
		Kind:        "offer-owners",
		Title:       "Публичная оферта для владельцев кофеен",
		Version:     "1.0",
		Revision:    revision(offerOwnersMD),
		PublishedAt: "2026-11-21",
		AppliesTo:   []string{"owner"},
		ContentMD:   strings.TrimSpace(offerOwnersMD) + "\n",
	},
	{
		Kind:        "privacy",
		Title:       "Политика обработки персональных данных",
		Version:     "1.1",
		Revision:    revision(privacyMD),
		PublishedAt: "2026-12-07",
		AppliesTo:   []string{"client", "barista", "owner"},
		ContentMD:   strings.TrimSpace(privacyMD) + "\n",
	},
}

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
