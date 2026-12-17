package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/go-redis/redis/v8"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

const agyReasonPrefix = redisPrefix + "agy-account-reasons:"
const agyReasonLeaseKey = agyReasonPrefix + "lease"
const agyReasonCursorKey = agyReasonPrefix + "cursor"

func agyReasonRetryKey(t core.AccountReasonTarget) string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%d/%s/%s/%s", t.AccountID, t.IdentityKey, t.SupplierRecordID, t.UpstreamStatusRaw)))
	return fmt.Sprintf("%sretry:%x", agyReasonPrefix, digest)
}

// Only observe the AGY sync lease. Scheduled and targeted reads never have to
// wait for the reason worker, even if a supplier call is already in progress.
func (a *app) agyReasonsPaused(ctx context.Context) (bool, error) {
	running, err := a.redis.Exists(ctx, agyAccountSyncLeaseKey).Result()
	if err != nil || running > 0 {
		return true, err
	}
	var state core.AGYAccountSyncState
	if err := a.store.DB.WithContext(ctx).Select("next_run_at").First(&state, 1).Error; err != nil {
		return true, err
	}
	return state.NextRunAt != nil && !state.NextRunAt.After(time.Now().Add(accountReasonPoll)), nil
}

func (a *app) backfillAGYAccountReasons(parent context.Context) (resultErr error) {
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	values, err := a.store.Settings(ctx)
	reader := a.reasonReader()
	if err != nil || !core.AccountSyncConfigured(values) || reader == nil {
		return err
	}
	if paused, err := a.agyReasonsPaused(ctx); err != nil || paused {
		return err
	}
	token, err := randomToken()
	if err != nil {
		return err
	}
	locked, err := a.redis.SetNX(ctx, agyReasonLeaseKey, token, 45*time.Second).Result()
	if err != nil || !locked {
		return err
	}
	defer func() {
		release, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = releaseSend.Run(release, a.redis, []string{agyReasonLeaseKey}, token).Err()
	}()
	cursor, err := a.redis.Get(ctx, agyReasonCursorKey).Uint64()
	if err != nil && !errors.Is(err, redis.Nil) {
		return err
	}
	targets, err := a.store.MissingAGYAccountReasons(ctx, cursor, accountReasonBatchSize)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return a.redis.Del(ctx, agyReasonCursorKey).Err()
	}
	const source = "agy_status_reason_backfill"
	ctx = accountSyncTrace(ctx, source, 0, 0)
	summary, finish := beginSyncDiagnostic(ctx)
	summary.Outcome, summary.ErrorKind = "succeeded", ""
	defer func() {
		if resultErr != nil {
			summary.Outcome, summary.ErrorKind = "failed", syncDiagnosticError(resultErr)
		}
		finish()
	}()
	username, password := values.String("account_sync_website_username"), values.String("account_sync_website_password")
	for i, target := range targets {
		if paused, err := a.agyReasonsPaused(ctx); err != nil || paused {
			return err
		}
		if err := a.redis.Set(ctx, agyReasonCursorKey, target.AccountID, 24*time.Hour).Err(); err != nil {
			return err
		}
		key := agyReasonRetryKey(target)
		allowed, err := a.redis.SetNX(ctx, key, "waiting", time.Minute).Result()
		if err != nil {
			return err
		}
		if !allowed {
			summary.SkippedCount++
			continue
		}
		// ReadAccountReason uses only a cached website session and observes
		// the same supplier cooldown as regular reads. No new login or search.
		readCtx, stop := context.WithTimeout(accountSyncTrace(ctx, source, 0, target.AccountID), 8*time.Second)
		reason, readErr := reader.ReadAccountReason(readCtx, username, password, target.SupplierRecordID, target.Status)
		stop()
		if readErr == nil && reason == nil {
			readErr = errors.New("missing AGY reason result")
		}
		if readErr != nil {
			summary.FailedCount++
			summary.Outcome, summary.ErrorKind = "failed", syncDiagnosticError(readErr)
			if seconds, _, _, _ := supplier.RetryDetails(readErr); seconds > 0 || errors.Is(readErr, supplier.ErrReasonSessionUnavailable) {
				return nil
			}
		} else {
			saved, err := a.store.SaveAGYAccountReason(ctx, target, *reason)
			if err != nil {
				return err
			}
			if saved {
				summary.UpdatedCount++
			} else {
				summary.SkippedCount++
			}
			if err := a.redis.Del(ctx, key).Err(); err != nil {
				return err
			}
		}
		if i+1 < len(targets) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
	if len(targets) < accountReasonBatchSize {
		return a.redis.Del(ctx, agyReasonCursorKey).Err()
	}
	return nil
}

func (a *app) runAGYAccountReasons(ctx context.Context) {
	for ctx.Err() == nil {
		if err := a.backfillAGYAccountReasons(ctx); err != nil && ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
			log.Print("AGY account reasons: background lookup could not complete, will retry later")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(accountReasonPoll):
		}
	}
}
