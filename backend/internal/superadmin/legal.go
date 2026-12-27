package superadmin

// Согласия на юридические документы. Факт акцепта пишется в legal_acceptances
// (internal/legal) вместе с версией, хешем текста, IP и User-Agent. Эта выборка
// нужна, чтобы «предъявить» согласие: кто, когда, какую редакцию и с какого
// адреса/клиента принял.

import (
	"context"
	"fmt"
	"time"
)

// LegalSummary — сколько раз принята редакция документа за окно.
type LegalSummary struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Count   int64  `json:"count"`
}

// LegalAcceptance — конкретный акцепт.
type LegalAcceptance struct {
	Email      string `json:"email"`
	Role       string `json:"role"`
	Kind       string `json:"kind"`
	Version    string `json:"version"`
	Hash       string `json:"hash"`
	SHA256     string `json:"sha256"`
	AcceptedAt string `json:"accepted_at"`
	IP         string `json:"ip"`
	UserAgent  string `json:"user_agent"`
}

// LegalAcceptances — сводка и последние акцепты за окно.
type LegalAcceptances struct {
	WindowDays int               `json:"window_days"`
	Summary    []LegalSummary    `json:"summary"`
	Rows       []LegalAcceptance `json:"rows"`
}

// LegalAcceptances собирает акцепты за последние days дней.
func (s *Store) LegalAcceptances(ctx context.Context, days int, now time.Time) (LegalAcceptances, error) {
	from := now.AddDate(0, 0, -days)
	out := LegalAcceptances{
		WindowDays: days,
		Summary:    []LegalSummary{},
		Rows:       []LegalAcceptance{},
	}

	summaryRows, err := s.pool.Query(ctx, `
		SELECT document_kind, document_version, count(*)
		FROM legal_acceptances
		WHERE accepted_at >= $1
		GROUP BY 1, 2
		ORDER BY 3 DESC, 1, 2`, from)
	if err != nil {
		return out, fmt.Errorf("superadmin: legal summary: %w", err)
	}
	for summaryRows.Next() {
		var s LegalSummary
		if err := summaryRows.Scan(&s.Kind, &s.Version, &s.Count); err != nil {
			summaryRows.Close()
			return out, fmt.Errorf("superadmin: legal summary scan: %w", err)
		}
		out.Summary = append(out.Summary, s)
	}
	if err := summaryRows.Err(); err != nil {
		summaryRows.Close()
		return out, err
	}
	summaryRows.Close()

	rows, err := s.pool.Query(ctx, `
		SELECT COALESCE(NULLIF(la.email, ''), u.email::text, ''), COALESCE(u.role::text, ''),
		       la.document_kind, la.document_version, la.document_hash,
		       la.document_sha256, la.accepted_at, la.ip, la.user_agent
		FROM legal_acceptances la
		LEFT JOIN users u ON u.id = la.user_id
		WHERE la.accepted_at >= $1
		ORDER BY la.accepted_at DESC
		LIMIT 1000`, from)
	if err != nil {
		return out, fmt.Errorf("superadmin: legal rows: %w", err)
	}
	defer rows.Close()

	msk := time.FixedZone("MSK", 3*60*60)
	for rows.Next() {
		var a LegalAcceptance
		var at time.Time
		if err := rows.Scan(&a.Email, &a.Role, &a.Kind, &a.Version, &a.Hash,
			&a.SHA256, &at, &a.IP, &a.UserAgent); err != nil {
			return out, fmt.Errorf("superadmin: legal row scan: %w", err)
		}
		a.AcceptedAt = at.In(msk).Format("2006-01-02 15:04:05")
		out.Rows = append(out.Rows, a)
	}
	return out, rows.Err()
}
