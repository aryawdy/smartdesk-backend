package ticket

import (
	"net/http"
	"testing"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/platform/apperr"
)

func TestCheckTransition(t *testing.T) {
	tests := []struct {
		name       string
		from, to   domain.Status
		role       domain.Role
		wantStatus int // 0 means allowed
	}{
		{"technician starts work", domain.StatusAssigned, domain.StatusInProgress, domain.RoleTechnician, 0},
		{"technician resolves", domain.StatusInProgress, domain.StatusResolved, domain.RoleTechnician, 0},
		{"customer closes resolved ticket", domain.StatusResolved, domain.StatusClosed, domain.RoleCustomer, 0},
		{"customer reopens resolved ticket", domain.StatusResolved, domain.StatusInProgress, domain.RoleCustomer, 0},
		{"supervisor reopens closed ticket", domain.StatusClosed, domain.StatusInProgress, domain.RoleSupervisor, 0},
		{"technician cannot reopen closed ticket", domain.StatusClosed, domain.StatusInProgress, domain.RoleTechnician, http.StatusForbidden},
		{"customer cannot start work", domain.StatusAssigned, domain.StatusInProgress, domain.RoleCustomer, http.StatusForbidden},
		{"cannot skip to resolved", domain.StatusAssigned, domain.StatusResolved, domain.RoleTechnician, http.StatusUnprocessableEntity},
		{"cannot close unresolved ticket", domain.StatusInProgress, domain.StatusClosed, domain.RoleSupervisor, http.StatusUnprocessableEntity},
		{"same status is rejected", domain.StatusOpen, domain.StatusOpen, domain.RoleSupervisor, http.StatusUnprocessableEntity},
		{"only supervisor resolves escalated", domain.StatusEscalated, domain.StatusResolved, domain.RoleTechnician, http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckTransition(tt.from, tt.to, tt.role)
			if tt.wantStatus == 0 {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			appErr, ok := apperr.As(err)
			if !ok || appErr.Status != tt.wantStatus {
				t.Fatalf("got %v, want status %d", err, tt.wantStatus)
			}
		})
	}
}

func TestEveryStatusHasKnownTargets(t *testing.T) {
	for from, targets := range transitions {
		if !from.Valid() {
			t.Errorf("invalid source status %q", from)
		}
		for to := range targets {
			if !to.Valid() {
				t.Errorf("invalid target status %q from %q", to, from)
			}
		}
	}
}
