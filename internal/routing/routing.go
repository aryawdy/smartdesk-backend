// Package routing chooses the technician for a ticket: matching skill first,
// then lowest active load.
package routing

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/platform/db"
)

type Candidate struct {
	ID         uuid.UUID
	Name       string
	Skills     []string
	ActiveLoad int
}

// Pick returns the best candidate for a category. Candidates whose skills
// include the category are preferred; if nobody matches, the least loaded
// technician is used so a ticket is never left unassigned while staff are free.
// Ties are broken by ID to keep the choice deterministic.
func Pick(candidates []Candidate, category domain.Category, exclude uuid.UUID) (Candidate, bool) {
	var pool []Candidate
	for _, c := range candidates {
		if c.ID != exclude {
			pool = append(pool, c)
		}
	}
	if len(pool) == 0 {
		return Candidate{}, false
	}
	skilled := slices.DeleteFunc(slices.Clone(pool), func(c Candidate) bool {
		return !slices.Contains(c.Skills, string(category))
	})
	if len(skilled) > 0 {
		pool = skilled
	}
	best := pool[0]
	for _, c := range pool[1:] {
		if c.ActiveLoad < best.ActiveLoad ||
			(c.ActiveLoad == best.ActiveLoad && c.ID.String() < best.ID.String()) {
			best = c
		}
	}
	return best, true
}

// Candidates loads active technicians with their current number of active tickets.
func Candidates(ctx context.Context, q db.DBTX) ([]Candidate, error) {
	rows, err := q.Query(ctx, `
		SELECT u.id, u.name, u.skills,
		       (SELECT count(*) FROM assignments a
		          JOIN tickets t ON t.id = a.ticket_id
		         WHERE a.technician_id = u.id AND a.status = 'active'
		           AND t.status NOT IN ('resolved','closed'))
		FROM users u
		WHERE u.role = 'technician' AND u.status = 'active'`)
	if err != nil {
		return nil, fmt.Errorf("query technicians: %w", err)
	}
	defer rows.Close()
	var out []Candidate
	for rows.Next() {
		var c Candidate
		if err := rows.Scan(&c.ID, &c.Name, &c.Skills, &c.ActiveLoad); err != nil {
			return nil, fmt.Errorf("scan technician: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
