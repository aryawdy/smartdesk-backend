package identity

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/platform/auth"
)

type seedUser struct {
	name, email string
	role        domain.Role
	level       *string
	skills      []string
}

func ptr(s string) *string { return &s }

// Demo staff and customer, mirroring the people shown in the mobile prototype.
var demoUsers = []seedUser{
	{"Ahmad Fauzi", "ahmad.fauzi@smartdesk.test", domain.RoleCustomer, nil, nil},
	{"Budi Santoso", "budi.santoso@smartdesk.test", domain.RoleTechnician, ptr("L2"), []string{"network_server", "hardware"}},
	{"Maya Sari", "maya.sari@smartdesk.test", domain.RoleTechnician, ptr("L2"), []string{"software", "account"}},
	{"Hendra Pratama", "hendra.pratama@smartdesk.test", domain.RoleSupervisor, nil, nil},
}

// SeedDemo inserts the demo accounts when missing. All share the given
// password, which the caller supplies (never hardcoded).
func SeedDemo(ctx context.Context, pool *pgxpool.Pool, password string) error {
	hash, err := auth.HashPassword(password)
	if err != nil {
		return fmt.Errorf("hash demo password: %w", err)
	}
	for _, u := range demoUsers {
		skills := u.skills
		if skills == nil {
			skills = []string{}
		}
		_, err := pool.Exec(ctx, `
			INSERT INTO users (name, email, password_hash, role, level, skills)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (lower(email)) DO NOTHING`,
			u.name, u.email, hash, u.role, u.level, skills)
		if err != nil {
			return fmt.Errorf("seed %s: %w", u.email, err)
		}
	}
	return nil
}
