.PHONY: build run test test-integration vet fmt train db-up db-down

build:
	go build -o bin/api ./cmd/api

run:
	go run ./cmd/api

vet:
	go vet ./...

fmt:
	gofmt -l -w .

# Unit tests only (the integration test skips itself without TEST_DATABASE_URL).
test:
	go test ./...

# Requires TEST_DATABASE_URL, e.g. postgres://user:pass@localhost:5432/postgres
# Uses a throwaway schema and drops it afterwards.
test-integration:
	go test -count=1 -v ./internal/integration/...

# make train DATA=dataset.csv  -> model.json (then set MODEL_PATH=model.json)
train:
	go run ./cmd/trainer -in $(DATA) -out model.json

db-up:
	docker compose up -d postgres

db-down:
	docker compose down
