package ticket

import (
	"fmt"
	"slices"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/platform/apperr"
)

// transitions lists, for each status, the statuses it may move to and the
// roles allowed to perform each move. Anything not listed is rejected, so a
// closed ticket cannot silently return to in_progress.
var transitions = map[domain.Status]map[domain.Status][]domain.Role{
	domain.StatusOpen: {
		domain.StatusAssigned:  {domain.RoleSupervisor},
		domain.StatusEscalated: {domain.RoleSupervisor},
	},
	domain.StatusAssigned: {
		domain.StatusInProgress: {domain.RoleTechnician, domain.RoleSupervisor},
		domain.StatusEscalated:  {domain.RoleTechnician, domain.RoleSupervisor},
	},
	domain.StatusInProgress: {
		domain.StatusWaitingCustomer: {domain.RoleTechnician, domain.RoleSupervisor},
		domain.StatusResolved:        {domain.RoleTechnician, domain.RoleSupervisor},
		domain.StatusEscalated:       {domain.RoleTechnician, domain.RoleSupervisor},
	},
	domain.StatusWaitingCustomer: {
		domain.StatusInProgress: {domain.RoleTechnician, domain.RoleSupervisor},
		domain.StatusResolved:   {domain.RoleTechnician, domain.RoleSupervisor},
		domain.StatusEscalated:  {domain.RoleTechnician, domain.RoleSupervisor},
	},
	domain.StatusEscalated: {
		domain.StatusInProgress: {domain.RoleTechnician, domain.RoleSupervisor},
		domain.StatusResolved:   {domain.RoleSupervisor},
	},
	domain.StatusResolved: {
		domain.StatusClosed:     {domain.RoleCustomer, domain.RoleTechnician, domain.RoleSupervisor},
		domain.StatusInProgress: {domain.RoleCustomer, domain.RoleTechnician, domain.RoleSupervisor}, // reopen
	},
	domain.StatusClosed: {
		domain.StatusInProgress: {domain.RoleSupervisor},
	},
}

// CheckTransition validates a status change for a role.
func CheckTransition(from, to domain.Status, role domain.Role) error {
	if from == to {
		return apperr.Unprocessable("no_change", fmt.Sprintf("ticket is already %s", from))
	}
	allowedRoles, ok := transitions[from][to]
	if !ok {
		return apperr.Unprocessable("invalid_transition",
			fmt.Sprintf("cannot change status from %s to %s", from, to))
	}
	if !slices.Contains(allowedRoles, role) {
		return apperr.Forbidden(fmt.Sprintf("your role cannot change status from %s to %s", from, to))
	}
	return nil
}
