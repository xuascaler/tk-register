package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"goapi-tk-register/server/internal/core"
)

const agyAccountLookupAPIPath = agyAccountsAPIPath + "/lookup"

// The public AGY lookup uses the same contract as Claude, but its account
// storage and request allowance are separate. It never starts a collection.
func (a *app) agyAccountLookupAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Use GET to look up an account.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	user, _, valid := a.authenticateBearer(w, r, core.AccountsReadScope)
	if !valid {
		return
	}
	key := redisPrefix + "agy-account-lookup:" + strconv.FormatUint(user.ID, 10)
	retry, err := loginAttempt.Run(ctx, a.redis, []string{key}, 600, 60).Int()
	if err != nil {
		internal(w)
		return
	}
	if retry > 0 {
		rateFailure(w, retry)
		return
	}
	username, account, valid := lookupParameters(r)
	if !valid {
		fail(w, 400, "INVALID_REQUEST", "Provide exactly one username and account query parameter. Do not send a request body.")
		return
	}
	// Website access to members or all users never expands a personal token's
	// ownership scope. Missing and unauthorized accounts are indistinguishable.
	if username != core.NormalizeEmail(user.Email) {
		fail(w, 404, "ACCOUNT_NOT_FOUND", "The requested account was not found.")
		return
	}
	row, err := a.store.LookupAGYSyncedAccountForUser(ctx, user.ID, "tk-register-0", account)
	if errors.Is(err, core.ErrNotFound) {
		fail(w, 404, "ACCOUNT_NOT_FOUND", "The requested account was not found.")
		return
	}
	if core.IsValidationError(err) {
		fail(w, 400, "INVALID_REQUEST", "Provide a valid account query parameter.")
		return
	}
	if err != nil {
		logUnexpectedVendorFailure(w, err)
		internal(w)
		return
	}
	settings, err := a.store.Settings(ctx)
	if err != nil {
		internal(w)
		return
	}
	ok(w, publicAccountLookup(row, user.Email, settings.Int("account_sync_interval_seconds")))
}
