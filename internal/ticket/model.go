package ticket

import (
	"time"

	"github.com/google/uuid"

	"github.com/aryawdy/smartdesk-backend/internal/audit"
	"github.com/aryawdy/smartdesk-backend/internal/domain"
)

type Person struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

type Assignee struct {
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Level *string   `json:"level"`
}

type SLA struct {
	ResponseDeadline   time.Time  `json:"response_deadline"`
	ResolutionDeadline time.Time  `json:"resolution_deadline"`
	RespondedAt        *time.Time `json:"responded_at"`
	ResolvedAt         *time.Time `json:"resolved_at"`
	EscalationLevel    int        `json:"escalation_level"`
	// RemainingSeconds until the resolution deadline; negative once breached,
	// and nil when the ticket is already resolved.
	RemainingSeconds *int64 `json:"remaining_seconds"`
}

// Ticket is the summary shape used in lists and as the base of Detail.
type Ticket struct {
	ID          uuid.UUID       `json:"id"`
	Code        string          `json:"code"`
	Subject     string          `json:"subject"`
	Description string          `json:"description"`
	Category    domain.Category `json:"category"`
	Priority    domain.Priority `json:"priority"`
	Status      domain.Status   `json:"status"`
	Probability float64         `json:"probability"`
	NeedsReview bool            `json:"needs_review"`
	Version     int             `json:"version"`
	Asset       string          `json:"asset"`
	Location    string          `json:"location"`
	Customer    Person          `json:"customer"`
	Assignee    *Assignee       `json:"assignee"`
	SLA         *SLA            `json:"sla"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

type Prediction struct {
	PredictedPriority domain.Priority    `json:"predicted_priority"`
	Confidence        float64            `json:"confidence"`
	ClassScores       map[string]float64 `json:"class_scores"`
	ModelVersion      string             `json:"model_version"`
	NeedsReview       bool               `json:"needs_review"`
}

type Comment struct {
	ID         uuid.UUID   `json:"id"`
	AuthorID   uuid.UUID   `json:"author_id"`
	AuthorName string      `json:"author_name"`
	AuthorRole domain.Role `json:"author_role"`
	Body       string      `json:"body"`
	CreatedAt  time.Time   `json:"created_at"`
}

type Attachment struct {
	ID        uuid.UUID `json:"id"`
	Kind      string    `json:"kind"`
	Filename  string    `json:"filename"`
	Mime      string    `json:"mime"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
}

type Detail struct {
	Ticket
	Prediction  *Prediction  `json:"prediction"`
	Comments    []Comment    `json:"comments"`
	Attachments []Attachment `json:"attachments"`
	Timeline    []audit.Item `json:"timeline"`
}

type Page struct {
	Items  []Ticket `json:"items"`
	Total  int      `json:"total"`
	Limit  int      `json:"limit"`
	Offset int      `json:"offset"`
}

// Access is the minimum a caller needs to check who may touch a ticket.
type Access struct {
	TicketID   uuid.UUID
	CustomerID uuid.UUID
	AssigneeID *uuid.UUID
	Status     domain.Status
}

// CanView reports whether the user may read and comment on the ticket:
// its customer, its current technician, or any supervisor.
func (a Access) CanView(userID uuid.UUID, role domain.Role) bool {
	switch role {
	case domain.RoleSupervisor:
		return true
	case domain.RoleCustomer:
		return a.CustomerID == userID
	case domain.RoleTechnician:
		return a.AssigneeID != nil && *a.AssigneeID == userID
	}
	return false
}
