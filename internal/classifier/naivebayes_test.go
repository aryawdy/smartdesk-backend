package classifier

import (
	"math"
	"strings"
	"testing"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
)

func TestPreprocess(t *testing.T) {
	got := strings.Join(Preprocess("Server, DATABASE  tidak dapat diakses!! The 504-error"), " ")
	want := "server database tidak akses 504 error"
	if got != want {
		t.Fatalf("Preprocess = %q, want %q", got, want)
	}
}

func TestPredictSeedModel(t *testing.T) {
	m, err := NewDefault("")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		text string
		want domain.Priority
	}{
		{"Server database mati, semua pengguna tidak bisa akses", domain.PriorityUrgent},
		{"Seluruh jaringan kantor down", domain.PriorityUrgent},
		{"Koneksi VPN cabang putus berulang", domain.PriorityHigh},
		{"Printer offline tidak bisa cetak", domain.PriorityMedium},
		{"Lupa password email minta reset", domain.PriorityLow},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			p := m.Predict(tt.text)
			if p.Priority != tt.want {
				t.Errorf("priority = %s (%.2f), want %s", p.Priority, p.Confidence, tt.want)
			}
			var sum float64
			for _, v := range p.Scores {
				sum += v
			}
			if math.Abs(sum-1) > 1e-9 {
				t.Errorf("scores sum = %v, want 1", sum)
			}
			if p.ModelVersion == "" {
				t.Error("model version must be set")
			}
		})
	}
}

func TestPredictUnknownTextHasLowConfidence(t *testing.T) {
	m, err := NewDefault("")
	if err != nil {
		t.Fatal(err)
	}
	p := m.Predict("zzz qqq xyzzy")
	if p.Confidence >= 0.5 {
		t.Errorf("confidence for out-of-vocabulary text = %.2f, want < 0.5", p.Confidence)
	}
}

func TestModelRoundTrip(t *testing.T) {
	m, err := NewDefault("")
	if err != nil {
		t.Fatal(err)
	}
	data, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadModel(data)
	if err != nil {
		t.Fatal(err)
	}
	a, b := m.Predict("server mati"), loaded.Predict("server mati")
	if a.Priority != b.Priority || a.Confidence != b.Confidence {
		t.Errorf("round trip changed prediction: %+v vs %+v", a, b)
	}
}

func TestTrainRejectsMissingClass(t *testing.T) {
	_, err := Train([]Sample{{Text: "a b", Priority: domain.PriorityLow}})
	if err == nil {
		t.Fatal("expected error for missing classes")
	}
}
