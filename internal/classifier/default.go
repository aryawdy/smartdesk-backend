package classifier

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"
)

//go:embed seed.csv
var seedCSV []byte

// NewDefault returns the model stored at modelPath when given, otherwise a
// model trained from the embedded seed corpus. The seed corpus is only a
// bootstrap: train on the real dataset with cmd/trainer before production.
func NewDefault(modelPath string) (*Model, error) {
	if modelPath != "" {
		data, err := os.ReadFile(modelPath)
		if err != nil {
			return nil, fmt.Errorf("read model %s: %w", modelPath, err)
		}
		return LoadModel(data)
	}
	samples, err := ReadCSV(bytes.NewReader(seedCSV))
	if err != nil {
		return nil, err
	}
	return Train(samples)
}
