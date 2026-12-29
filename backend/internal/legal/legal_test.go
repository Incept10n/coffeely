package legal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestDocumentFullSHA256(t *testing.T) {
	for _, meta := range All() {
		doc, ok := ByKind(meta.Kind)
		if !ok {
			t.Fatalf("нет документа %s", meta.Kind)
		}
		if len(doc.Revision) != 16 {
			t.Fatalf("%s: revision должен остаться 16 hex, получили %q", doc.Kind, doc.Revision)
		}
		if len(doc.SHA256) != 64 {
			t.Fatalf("%s: sha256 должен быть 64 hex, получили %q", doc.Kind, doc.SHA256)
		}
		sum := sha256.Sum256([]byte(doc.ContentMD))
		if got := hex.EncodeToString(sum[:]); got != doc.SHA256 {
			t.Fatalf("%s: sha256 не совпадает с content_md: %s != %s", doc.Kind, got, doc.SHA256)
		}
	}
}

func TestRenderAcceptanceEmail(t *testing.T) {
	payload, err := json.Marshal(acceptanceEmailPayload{
		AcceptedAt: "2026-12-27T16:45:00Z",
		IP:         "203.0.113.10",
		UserAgent:  `Mozilla/5.0 <script>alert(1)</script>`,
		Documents: []acceptanceEmailDoc{{
			Kind:        "privacy",
			Title:       "Политика обработки персональных данных",
			Version:     "2.0",
			PublishedAt: "2026-12-26",
			SHA256:      strings.Repeat("a", 64),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	subject, body, err := renderAcceptanceEmail(payload, "https://coffeely.inceptech.ru/", "https://owner.coffeely.inceptech.ru")
	if err != nil {
		t.Fatal(err)
	}
	if subject == "" {
		t.Fatal("пустая тема письма")
	}
	for _, want := range []string{
		"Политика обработки персональных данных", "Редакция 2.0 от 26.12.2026",
		strings.Repeat("a", 64), "27.12.2026 19:45:00 (МСК)", "203.0.113.10",
		"https://coffeely.inceptech.ru/privacy",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("в письме нет %q", want)
		}
	}
	if strings.Contains(body, "<script>") {
		t.Fatal("User-Agent не экранирован")
	}
}
