// Package domain holds the vocabulary shared by every feature package:
// roles, priorities, categories and ticket statuses. It imports nothing.
package domain

type Role string

const (
	RoleCustomer   Role = "customer"
	RoleTechnician Role = "technician"
	RoleSupervisor Role = "supervisor"
)

func (r Role) Valid() bool {
	return r == RoleCustomer || r == RoleTechnician || r == RoleSupervisor
}

type Priority string

const (
	PriorityLow    Priority = "low"
	PriorityMedium Priority = "medium"
	PriorityHigh   Priority = "high"
	PriorityUrgent Priority = "urgent"
)

// AllPriorities is ordered from least to most severe.
var AllPriorities = []Priority{PriorityLow, PriorityMedium, PriorityHigh, PriorityUrgent}

func (p Priority) Valid() bool {
	for _, v := range AllPriorities {
		if v == p {
			return true
		}
	}
	return false
}

type Category string

const (
	CategoryNetworkServer Category = "network_server"
	CategorySoftware      Category = "software"
	CategoryHardware      Category = "hardware"
	CategoryAccount       Category = "account"
	CategoryOther         Category = "other"
)

var AllCategories = []Category{
	CategoryNetworkServer, CategorySoftware, CategoryHardware, CategoryAccount, CategoryOther,
}

func (c Category) Valid() bool {
	for _, v := range AllCategories {
		if v == c {
			return true
		}
	}
	return false
}

type Status string

const (
	StatusOpen            Status = "open"
	StatusAssigned        Status = "assigned"
	StatusInProgress      Status = "in_progress"
	StatusWaitingCustomer Status = "waiting_customer"
	StatusEscalated       Status = "escalated"
	StatusResolved        Status = "resolved"
	StatusClosed          Status = "closed"
)

func (s Status) Valid() bool {
	switch s {
	case StatusOpen, StatusAssigned, StatusInProgress, StatusWaitingCustomer,
		StatusEscalated, StatusResolved, StatusClosed:
		return true
	}
	return false
}

// IsActive reports whether the ticket still counts as work in progress
// (used for technician load and SLA monitoring).
func (s Status) IsActive() bool {
	return s != StatusResolved && s != StatusClosed
}
