// Package classifier implements Multinomial Naive Bayes priority prediction.
// It sits behind the Classifier interface so it can be replaced by a remote
// ML service without touching the ticket logic.
package classifier

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
)

// Prediction is the classifier output stored with every ticket for audit.
type Prediction struct {
	Priority     domain.Priority
	Scores       map[domain.Priority]float64 // posterior probability per class, sums to 1
	Confidence   float64                     // highest posterior probability
	ModelVersion string
}

type Classifier interface {
	Predict(text string) Prediction
}

// Sample is one labelled training example.
type Sample struct {
	Text     string
	Priority domain.Priority
}

// Model is a trained Multinomial Naive Bayes model (JSON serializable).
type Model struct {
	Version  string                                 `json:"version"`
	LogPrior map[domain.Priority]float64            `json:"log_prior"`
	LogLik   map[domain.Priority]map[string]float64 `json:"log_likelihood"`
	// Unseen holds log P(unknown word | class) under Laplace smoothing.
	Unseen map[domain.Priority]float64 `json:"unseen"`
}

// Train builds a model using Laplace (add-one) smoothing.
func Train(samples []Sample) (*Model, error) {
	if len(samples) == 0 {
		return nil, errors.New("no training samples")
	}
	docCount := map[domain.Priority]int{}
	wordCount := map[domain.Priority]map[string]int{}
	totalWords := map[domain.Priority]int{}
	vocab := map[string]struct{}{}

	for _, s := range samples {
		if !s.Priority.Valid() {
			return nil, fmt.Errorf("invalid priority label %q", s.Priority)
		}
		docCount[s.Priority]++
		if wordCount[s.Priority] == nil {
			wordCount[s.Priority] = map[string]int{}
		}
		for _, tok := range Preprocess(s.Text) {
			wordCount[s.Priority][tok]++
			totalWords[s.Priority]++
			vocab[tok] = struct{}{}
		}
	}
	for _, p := range domain.AllPriorities {
		if docCount[p] == 0 {
			return nil, fmt.Errorf("training data has no samples for class %q", p)
		}
	}

	m := &Model{
		LogPrior: map[domain.Priority]float64{},
		LogLik:   map[domain.Priority]map[string]float64{},
		Unseen:   map[domain.Priority]float64{},
	}
	v := float64(len(vocab))
	for _, p := range domain.AllPriorities {
		m.LogPrior[p] = math.Log(float64(docCount[p]) / float64(len(samples)))
		denom := float64(totalWords[p]) + v
		m.LogLik[p] = make(map[string]float64, len(vocab))
		for w := range vocab {
			m.LogLik[p][w] = math.Log((float64(wordCount[p][w]) + 1) / denom)
		}
		m.Unseen[p] = math.Log(1 / denom)
	}
	m.Version = "nb-" + fingerprint(samples)
	return m, nil
}

// Predict implements Classifier. Words outside the vocabulary are ignored so
// they cannot bias one class over another.
func (m *Model) Predict(text string) Prediction {
	logScore := make(map[domain.Priority]float64, len(domain.AllPriorities))
	tokens := Preprocess(text)
	for _, p := range domain.AllPriorities {
		s := m.LogPrior[p]
		for _, tok := range tokens {
			if ll, ok := m.LogLik[p][tok]; ok {
				s += ll
			}
		}
		logScore[p] = s
	}

	// Softmax with max-subtraction for numerical stability.
	maxLog := math.Inf(-1)
	for _, s := range logScore {
		maxLog = math.Max(maxLog, s)
	}
	var sum float64
	probs := make(map[domain.Priority]float64, len(logScore))
	for p, s := range logScore {
		probs[p] = math.Exp(s - maxLog)
		sum += probs[p]
	}
	best := domain.AllPriorities[0]
	for _, p := range domain.AllPriorities {
		probs[p] /= sum
		if probs[p] > probs[best] {
			best = p
		}
	}
	return Prediction{Priority: best, Scores: probs, Confidence: probs[best], ModelVersion: m.Version}
}

func (m *Model) Marshal() ([]byte, error) { return json.MarshalIndent(m, "", "  ") }

func LoadModel(data []byte) (*Model, error) {
	var m Model
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("decode model: %w", err)
	}
	for _, p := range domain.AllPriorities {
		if _, ok := m.LogPrior[p]; !ok || m.LogLik[p] == nil {
			return nil, fmt.Errorf("model is missing class %q", p)
		}
	}
	return &m, nil
}

// ReadCSV parses "text,priority" rows (header optional).
func ReadCSV(r io.Reader) ([]Sample, error) {
	rows, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("read csv: %w", err)
	}
	var out []Sample
	for i, row := range rows {
		if len(row) < 2 {
			return nil, fmt.Errorf("row %d: expected 2 columns", i+1)
		}
		p := domain.Priority(strings.ToLower(strings.TrimSpace(row[1])))
		if i == 0 && p == "priority" {
			continue
		}
		out = append(out, Sample{Text: row[0], Priority: p})
	}
	return out, nil
}

func fingerprint(samples []Sample) string {
	lines := make([]string, len(samples))
	for i, s := range samples {
		lines[i] = string(s.Priority) + "|" + s.Text
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:4])
}
