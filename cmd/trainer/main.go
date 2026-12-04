// Command trainer trains a Naive Bayes priority model from a CSV file
// (columns: text,priority) and writes it as JSON for MODEL_PATH.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/aryawdy/smartdesk-backend/internal/classifier"
)

func main() {
	in := flag.String("in", "", "training CSV with columns text,priority")
	out := flag.String("out", "model.json", "output model file")
	flag.Parse()
	if *in == "" {
		fmt.Fprintln(os.Stderr, "usage: trainer -in dataset.csv [-out model.json]")
		os.Exit(2)
	}
	if err := run(*in, *out); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(in, out string) error {
	f, err := os.Open(in)
	if err != nil {
		return err
	}
	defer f.Close()
	samples, err := classifier.ReadCSV(f)
	if err != nil {
		return err
	}
	model, err := classifier.Train(samples)
	if err != nil {
		return err
	}
	data, err := model.Marshal()
	if err != nil {
		return err
	}
	if err := os.WriteFile(out, data, 0o644); err != nil {
		return err
	}
	fmt.Printf("trained %s on %d samples -> %s\n", model.Version, len(samples), out)
	return nil
}
