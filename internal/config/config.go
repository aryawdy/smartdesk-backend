// Package config loads runtime configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

type Config struct {
	HTTPAddr            string
	DatabaseURL         string
	JWTSecret           string
	AccessTTL           time.Duration
	RefreshTTL          time.Duration
	StorageDir          string
	ModelPath           string // optional trained model; embedded seed model is used when empty
	ConfidenceThreshold float64
	MaxUploadBytes      int64
	SignedURLTTL        time.Duration
	WorkerInterval      time.Duration
	SeedDemoData        bool
}

const minSecretLen = 32

func Load() (Config, error) {
	cfg := Config{
		HTTPAddr:            env("HTTP_ADDR", ":8080"),
		DatabaseURL:         os.Getenv("DATABASE_URL"),
		JWTSecret:           os.Getenv("JWT_SECRET"),
		StorageDir:          env("STORAGE_DIR", "./data/uploads"),
		ModelPath:           os.Getenv("MODEL_PATH"),
		ConfidenceThreshold: 0.5,
		MaxUploadBytes:      5 << 20,
	}
	var err error
	if cfg.AccessTTL, err = duration("ACCESS_TTL", 15*time.Minute); err != nil {
		return cfg, err
	}
	if cfg.RefreshTTL, err = duration("REFRESH_TTL", 30*24*time.Hour); err != nil {
		return cfg, err
	}
	if cfg.SignedURLTTL, err = duration("SIGNED_URL_TTL", 10*time.Minute); err != nil {
		return cfg, err
	}
	if cfg.WorkerInterval, err = duration("WORKER_INTERVAL", 30*time.Second); err != nil {
		return cfg, err
	}
	if v := os.Getenv("CONFIDENCE_THRESHOLD"); v != "" {
		f, perr := strconv.ParseFloat(v, 64)
		if perr != nil || f <= 0 || f >= 1 {
			return cfg, fmt.Errorf("CONFIDENCE_THRESHOLD must be a number between 0 and 1, got %q", v)
		}
		cfg.ConfidenceThreshold = f
	}
	cfg.SeedDemoData = os.Getenv("SEED_DEMO_DATA") == "true"

	if cfg.DatabaseURL == "" {
		return cfg, errors.New("DATABASE_URL is required")
	}
	if len(cfg.JWTSecret) < minSecretLen {
		return cfg, fmt.Errorf("JWT_SECRET is required and must be at least %d characters", minSecretLen)
	}
	return cfg, nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func duration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration like 15m, got %q", key, v)
	}
	return d, nil
}
