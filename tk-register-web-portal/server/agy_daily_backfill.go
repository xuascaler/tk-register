package main

import (
	"context"
	"errors"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"goapi-tk-register/server/internal/core"
)

// Operator-only, explicitly invoked seeding. This command neither downloads
// bills nor overwrites successful account days. The AGY worker consumes jobs.
func runAGYDailyBackfill() error {
	days, err := strconv.Atoi(env("TK_REGISTER_AGY_DAILY_BACKFILL_DAYS", "30"))
	if err != nil || days < 1 || days > 30 {
		return errors.New("AGY daily backfill must be between 1 and 30 days")
	}
	driver := strings.ToLower(env("TK_REGISTER_SQL_DRIVER", "mysql"))
	dsn := os.Getenv("TK_REGISTER_SQL_DSN")
	if err := validateDatabase(driver, dsn); err != nil {
		return err
	}
	store, err := core.OpenAGYWorker(driver, dsn, os.Getenv("TK_REGISTER_ENCRYPTION_KEY"))
	if err != nil {
		return err
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := store.EnsureAGYDailyUsageBackfill(ctx, time.Now().UTC(), days); err != nil {
		return err
	}
	log.Printf("tk-register agy_daily_usage backfill_seeded days=%d", days)
	return nil
}
