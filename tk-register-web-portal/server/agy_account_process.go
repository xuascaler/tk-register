package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-redis/redis/v8"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

// A dedicated invocation of the same binary has its own lifecycle and resource
// pool. It does not listen for HTTP, run Claude workers, or import SMTP settings.
func runAGYAccountProcess() error {
	driver := strings.ToLower(env("TK_REGISTER_SQL_DRIVER", "mysql"))
	dsn := os.Getenv("TK_REGISTER_SQL_DSN")
	if err := validateDatabase(driver, dsn); err != nil {
		return err
	}
	key := os.Getenv("TK_REGISTER_ENCRYPTION_KEY")
	store, err := core.OpenAGYWorker(driver, dsn, key)
	if err != nil {
		return err
	}
	defer store.Close()
	opts, err := redis.ParseURL(env("TK_REGISTER_REDIS_URL", os.Getenv("REDIS_CONN_STRING")))
	if err != nil {
		return errors.New("a valid TK Register Redis URL is required")
	}
	opts.DialTimeout, opts.ReadTimeout, opts.WriteTimeout = 5*time.Second, 3*time.Second, 3*time.Second
	client := redis.NewClient(opts)
	defer client.Close()
	probe, stop := context.WithTimeout(context.Background(), 5*time.Second)
	err = client.Ping(probe).Err()
	stop()
	if err != nil {
		return errors.New("AGY account worker could not connect to Redis")
	}
	website, err := supplier.NewCachedClient(client, key)
	if err != nil {
		return errors.New("AGY account worker could not initialize supplier sessions")
	}
	a := &app{store: store, redis: client, supplierClient: website, secret: key}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	log.Print("AGY account sync worker ready")
	dailyDone := make(chan struct{})
	go func() {
		defer close(dailyDone)
		a.runAGYDailyUsage(ctx)
	}()
	overviewDone := make(chan struct{})
	go func() {
		defer close(overviewDone)
		a.runAGYOverviewSummaries(ctx)
	}()
	exportDone := make(chan struct{})
	go func() {
		defer close(exportDone)
		a.runAGYBillExports(ctx)
	}()
	a.runAGYAccountWorker(ctx)
	cancel()
	<-dailyDone
	<-overviewDone
	<-exportDone
	return nil
}
