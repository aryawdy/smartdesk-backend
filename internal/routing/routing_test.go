package routing

import (
	"testing"

	"github.com/google/uuid"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
)

func id(n byte) uuid.UUID { return uuid.UUID{15: n} }

func TestPick(t *testing.T) {
	cands := []Candidate{
		{ID: id(1), Skills: []string{"software"}, ActiveLoad: 0},
		{ID: id(2), Skills: []string{"network_server"}, ActiveLoad: 3},
		{ID: id(3), Skills: []string{"network_server"}, ActiveLoad: 1},
	}
	t.Run("skill match then lowest load", func(t *testing.T) {
		got, ok := Pick(cands, domain.CategoryNetworkServer, uuid.Nil)
		if !ok || got.ID != id(3) {
			t.Fatalf("got %v ok=%v, want technician 3", got.ID, ok)
		}
	})
	t.Run("no skill match falls back to lowest load", func(t *testing.T) {
		got, ok := Pick(cands, domain.CategoryHardware, uuid.Nil)
		if !ok || got.ID != id(1) {
			t.Fatalf("got %v ok=%v, want technician 1", got.ID, ok)
		}
	})
	t.Run("excluded technician is skipped", func(t *testing.T) {
		got, ok := Pick(cands, domain.CategoryNetworkServer, id(3))
		if !ok || got.ID != id(2) {
			t.Fatalf("got %v ok=%v, want technician 2", got.ID, ok)
		}
	})
	t.Run("tie broken by id", func(t *testing.T) {
		tie := []Candidate{{ID: id(9)}, {ID: id(4)}}
		got, _ := Pick(tie, domain.CategoryOther, uuid.Nil)
		if got.ID != id(4) {
			t.Fatalf("got %v, want id 4", got.ID)
		}
	})
	t.Run("nobody available", func(t *testing.T) {
		if _, ok := Pick(nil, domain.CategoryOther, uuid.Nil); ok {
			t.Fatal("expected ok=false")
		}
	})
}
