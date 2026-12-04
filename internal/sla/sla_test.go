package sla

import (
	"testing"
	"time"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
)

func TestComputeDeadlines(t *testing.T) {
	created := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	d := Policy{Priority: domain.PriorityUrgent, ResponseMinutes: 15, ResolutionMinutes: 60}.Compute(created)
	if want := created.Add(15 * time.Minute); !d.Response.Equal(want) {
		t.Errorf("response = %v, want %v", d.Response, want)
	}
	if want := created.Add(time.Hour); !d.Resolution.Equal(want) {
		t.Errorf("resolution = %v, want %v", d.Resolution, want)
	}
}

func TestWarnAt(t *testing.T) {
	created := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	got := WarnAt(created, created.Add(100*time.Minute))
	if want := created.Add(80 * time.Minute); !got.Equal(want) {
		t.Errorf("WarnAt = %v, want %v", got, want)
	}
}
