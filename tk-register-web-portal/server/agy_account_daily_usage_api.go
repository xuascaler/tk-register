package main

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"goapi-tk-register/server/internal/core"
)

const agyAccountDailyUsageAPIPath = agyAccountsAPIPath + "/daily-usage"

func (a *app) agyAccountDailyUsageAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Use POST to query daily account usage.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	user, _, valid := a.authenticateBearer(w, r, core.AccountsReadScope)
	if !valid {
		return
	}
	// Count by user, not token, so token rotation cannot reset the batch limit.
	key := redisPrefix + "agy-account-daily-usage:" + strconv.FormatUint(user.ID, 10)
	retry, err := loginAttempt.Run(ctx, a.redis, []string{key}, 60, 60).Int()
	if err != nil {
		dailyUsageAPIUnavailable(w, ctx, err)
		return
	}
	if retry > 0 {
		rateFailure(w, retry)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		fail(w, 400, "INVALID_REQUEST", "Send username, accounts and date in the JSON request body.")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, "INVALID_CONTENT_TYPE", "Use application/json.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, dailyUsageAPIBodyLimit))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			fail(w, 413, "REQUEST_TOO_LARGE", "The JSON request body must not exceed 64 KiB.")
		} else {
			fail(w, 400, "INVALID_REQUEST", "Could not read the JSON request body.")
		}
		return
	}
	input, err := decodeDailyUsageAPIInput(body)
	if err != nil {
		fail(w, 400, "INVALID_REQUEST", "Provide username, 1 to 100 accounts, and date in one JSON object. Do not include extra or duplicate fields.")
		return
	}
	if input.Username != core.NormalizeEmail(user.Email) {
		fail(w, 404, "ACCOUNT_NOT_FOUND", "The requested account was not found.")
		return
	}
	if err := core.ValidateDailyUsageRange(input.Date, input.Date, time.Now()); err != nil {
		fail(w, 400, "INVALID_DATE", "Use YYYY-MM-DD for a complete day, no later than yesterday in Beijing time.")
		return
	}
	modelDetails, err := a.store.AGYAPIUserModelCostsEnabled(ctx)
	if err != nil {
		dailyUsageAPIUnavailable(w, ctx, err)
		return
	}
	out, err := a.store.AGYAccountDailyUsageBatch(ctx, user.ID, "tk-register-0", input.Accounts, input.Date, modelDetails)
	if err != nil {
		dailyUsageAPIUnavailable(w, ctx, err)
		return
	}
	ok(w, struct {
		Username string `json:"username"`
		core.DailyUsageBatchDTO
	}{Username: user.Email, DailyUsageBatchDTO: out})
}
