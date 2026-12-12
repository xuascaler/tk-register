package core

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
)

// AGY's overview reads its own account and bill tables. It intentionally has
// no raw/modified selector: every viewer uses the same saved AGY bill.
func (s *Store) AGYAccountsOverview(ctx context.Context, viewerID uint64, rawSources, start, end string, allTime bool, now time.Time) (AccountsOverview, error) {
	return s.readAGYAccountsOverview(ctx, viewerID, rawSources, start, end, allTime, now, false)
}

func (s *Store) AGYAdminAccountsOverview(ctx context.Context, viewerID uint64, rawSources, start, end string, allTime bool, now time.Time) (AccountsOverview, error) {
	return s.readAGYAccountsOverview(ctx, viewerID, rawSources, start, end, allTime, now, true)
}

func (s *Store) AGYAdminOverviewSources(ctx context.Context, viewerID uint64) ([]AccountSource, error) {
	// Sources describe the user directory, not a provider's account tables.
	return s.AdminOverviewSources(ctx, viewerID)
}

func (s *Store) readAGYAccountsOverview(ctx context.Context, viewerID uint64, rawSources, start, end string, allTime bool, now time.Time, administrative bool) (AccountsOverview, error) {
	var out AccountsOverview
	options := &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: s.DB.Dialector.Name() != "sqlite"}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scoped := *s
		scoped.DB = tx
		scope, err := scoped.agyOverviewScope(ctx, viewerID, rawSources, administrative)
		if err != nil {
			return err
		}
		out, err = scoped.aggregateAGYAccountsOverview(ctx, scope, start, end, allTime, now)
		return err
	}, options)
	return out, err
}

// Summary generation calls these two helpers inside its publication read
// transaction, without starting a nested transaction or requesting the supplier.
func (s *Store) agyOverviewScope(ctx context.Context, viewerID uint64, rawSources string, administrative bool) (overviewScope, error) {
	if administrative {
		return s.adminAGYOverviewScope(ctx, viewerID, rawSources)
	}
	visibility, err := s.ResolveVisibility(ctx, viewerID, rawSources)
	if err != nil {
		return overviewScope{}, err
	}
	sources, err := s.MemberSources(ctx, viewerID)
	if err != nil {
		return overviewScope{}, err
	}
	selected := map[string]bool{"myself": visibility.Self}
	for _, id := range visibility.Sources {
		selected[idString(id)] = true
	}
	scope := overviewScope{sourceExpr: "COALESCE(h.source_user_id, 0)"}
	for _, source := range sources {
		if visibility.All || selected[source.ID] {
			scope.sources = append(scope.sources, source)
		}
	}
	scope.base = func() *gorm.DB {
		return s.DB.WithContext(ctx).Table("agy_synced_accounts a").
			Joins("JOIN user_hierarchy h ON h.descendant_user_id = a.user_id AND h.ancestor_user_id = ?", viewerID).
			Where("a.user_id IN (?)", visibility.Owners(s.DB))
	}
	return scope, nil
}

func (s *Store) adminAGYOverviewScope(ctx context.Context, viewerID uint64, rawSources string) (overviewScope, error) {
	sources, err := s.AGYAdminOverviewSources(ctx, viewerID)
	if err != nil {
		return overviewScope{}, err
	}
	if len(rawSources) > 8192 {
		return overviewScope{}, vendorError(400, "INVALID_SOURCE", "Invalid source selection.")
	}
	all := rawSources == "" || rawSources == "all"
	selected := map[string]bool{}
	if !all && rawSources != "none" {
		valid := make(map[string]bool, len(sources))
		for _, source := range sources {
			valid[source.ID] = true
		}
		for _, value := range strings.Split(rawSources, ",") {
			if value != "myself" {
				id, parseErr := ParseBusinessID(value)
				if parseErr != nil {
					return overviewScope{}, vendorError(400, "INVALID_SOURCE", "Choose existing users from the source list.")
				}
				if id == viewerID {
					value = "myself"
				}
			}
			if !valid[value] {
				return overviewScope{}, vendorError(400, "INVALID_SOURCE", "Choose existing users from the source list.")
			}
			selected[value] = true
		}
	}
	scope := overviewScope{sourceExpr: fmt.Sprintf("CASE WHEN a.user_id = %d THEN 0 ELSE a.user_id END", viewerID)}
	ownerIDs := make([]uint64, 0, len(sources))
	for _, source := range sources {
		if !all && !selected[source.ID] {
			continue
		}
		scope.sources = append(scope.sources, source)
		id := viewerID
		if source.ID != "myself" {
			id, _ = ParseBusinessID(source.ID)
		}
		ownerIDs = append(ownerIDs, id)
	}
	scope.base = func() *gorm.DB {
		q := s.DB.WithContext(ctx).Table("agy_synced_accounts a")
		if len(ownerIDs) == 0 {
			return q.Where("1 = 0")
		}
		return q.Where("a.user_id IN ?", ownerIDs)
	}
	return scope, nil
}

func (s *Store) aggregateAGYAccountsOverview(ctx context.Context, scope overviewScope, start, end string, allTime bool, now time.Time) (AccountsOverview, error) {
	return s.aggregateAGYOverviewWithHistory(ctx, scope, start, end, allTime, now, nil)
}

// Only the personal all-time build needs source-specific date rows. Capture
// them before periodModelUsage merges the token counts across sources.
func (s *Store) aggregateAGYOverviewWithHistory(ctx context.Context, scope overviewScope, start, end string, allTime bool, now time.Time, history agyOverviewDailyHistory) (AccountsOverview, error) {
	out := AccountsOverview{Timezone: "Asia/Shanghai", CollectionTime: "03:30", Sources: []OverviewSource{}, Rows: []DailyUsageRowDTO{}, ModelCosts: []OverviewModelCost{}, Days: []OverviewDay{}}
	var err error
	out.ExchangeRate, err = s.ExchangeRate(ctx)
	if err != nil {
		return out, err
	}
	bySource := map[string]int{}
	for _, source := range scope.sources {
		bySource[source.ID] = len(out.Sources)
		out.Sources = append(out.Sources, OverviewSource{AccountSource: source, Statuses: map[string]int64{}})
	}
	base, sourceExpr := scope.base, scope.sourceExpr
	var stats []struct {
		Source uint64
		Status string
		Total  int64
	}
	err = base().Select(sourceExpr + " AS source, COALESCE(NULLIF(a.snapshot_status, ''), 'unknown') AS status, COUNT(*) AS total").
		Group(sourceExpr + ", a.snapshot_status").Scan(&stats).Error
	if err != nil {
		return out, err
	}
	for _, stat := range stats {
		if i, ok := bySource[overviewSourceID(stat.Source)]; ok {
			out.Sources[i].Total += stat.Total
			out.Sources[i].Statuses[stat.Status] += stat.Total
		}
	}
	var accounts []struct {
		ID                  uint64
		Source              uint64
		Plan                string
		CreatedAt           time.Time
		CurrentSubmissionID *uint64
		LastSuccessAt       *time.Time
	}
	columns := "a.id, a.plan, a.created_at, a.current_submission_id, a.last_success_at"
	if history != nil {
		columns += ", " + sourceExpr + " AS source"
	}
	if err = base().Select(columns).Scan(&accounts).Error; err != nil {
		return out, err
	}
	for _, account := range accounts {
		if account.LastSuccessAt != nil && (out.LatestAccountData == nil || account.LastSuccessAt.After(*out.LatestAccountData)) {
			out.LatestAccountData = account.LastSuccessAt
		}
	}
	days := func() *gorm.DB {
		return base().Joins("JOIN agy_account_usage_days d ON d.account_id = a.id AND d.identity_key = a.identity_key").Where("d.last_success_at IS NOT NULL AND d.usage_date < ?", now.In(agyDailyZone).Format("2006-01-02"))
	}
	var firstSuccess []struct {
		AccountID uint64
		Date      string
	}
	if err = days().Select("a.id AS account_id, MIN(d.usage_date) AS date").Group("a.id").Scan(&firstSuccess).Error; err != nil {
		return out, err
	}
	firstByAccount := map[uint64]string{}
	for _, day := range firstSuccess {
		firstByAccount[day.AccountID] = day.Date
		if out.EarliestDate == nil || day.Date < *out.EarliestDate {
			date := day.Date
			out.EarliestDate = &date
		}
	}
	yesterday := now.In(agyDailyZone).AddDate(0, 0, -1)
	if allTime {
		end = yesterday.Format("2006-01-02")
		start = end
		if out.EarliestDate != nil {
			start = *out.EarliestDate
		}
	} else if start == "" && end == "" {
		end = yesterday.Format("2006-01-02")
		start = yesterday.AddDate(0, 0, -6).Format("2006-01-02")
	}
	if err = ValidateOverviewRange(start, end, now); err != nil {
		return out, err
	}
	out.StartDate, out.EndDate = start, end
	rangeDays := func() *gorm.DB { return days().Where("d.usage_date BETWEEN ? AND ?", start, end) }
	usage, err := loadAGYOverviewLines(ctx, rangeDays(), sourceExpr)
	if err != nil {
		return out, err
	}
	daily, costs, err := periodModelUsage(usage, start, end)
	if err != nil {
		return out, err
	}
	if err = out.assignOverviewModels(daily, costs); err != nil {
		return out, err
	}
	var coverage []struct {
		Source    uint64
		Date      string
		Collected int64
	}
	if err = rangeDays().Select(sourceExpr + " AS source, d.usage_date AS date, COUNT(*) AS collected").Group(sourceExpr + ", d.usage_date").Scan(&coverage).Error; err != nil {
		return out, err
	}
	coverageByDate := map[string]int64{}
	for _, day := range coverage {
		coverageByDate[day.Date] += day.Collected
		if history != nil {
			history.source(day.Date, overviewSourceID(day.Source)).Collected = day.Collected
		}
		if i, ok := bySource[overviewSourceID(day.Source)]; ok {
			out.Sources[i].CollectedDays += day.Collected
			out.Sources[i].TotalCostDays++
		}
	}
	var knownSources []struct {
		Source uint64
		Count  int64
	}
	if err = rangeDays().Select(sourceExpr + " AS source, COUNT(DISTINCT a.id) AS count").Group(sourceExpr).Scan(&knownSources).Error; err != nil {
		return out, err
	}
	for _, known := range knownSources {
		if i, ok := bySource[overviewSourceID(known.Source)]; ok {
			out.Sources[i].CostKnown = known.Count
		}
	}
	// AGY imports can include successful bills older than the local account.
	// The first known successful bill extends its cohort backwards. Availability
	// still follows Claude's rule: any successful account makes that day usable.
	cohorts := make([]string, 0, len(accounts))
	bySourceCohort := map[string][]string{}
	for _, account := range accounts {
		if account.CurrentSubmissionID == nil || !strings.HasPrefix(account.Plan, "agy/") {
			continue
		}
		date := account.CreatedAt.In(agyDailyZone).Format("2006-01-02")
		if earlier, ok := firstByAccount[account.ID]; ok && earlier < date {
			date = earlier
		}
		cohorts = append(cohorts, date)
		if history != nil {
			source := overviewSourceID(account.Source)
			bySourceCohort[source] = append(bySourceCohort[source], date)
		}
	}
	if history != nil {
		if err = history.capture(end, usage, bySourceCohort); err != nil {
			return out, err
		}
	}
	sort.Strings(cohorts)
	first, _ := time.ParseInLocation("2006-01-02", start, agyDailyZone)
	last, _ := time.ParseInLocation("2006-01-02", end, agyDailyZone)
	expected := 0
	for date := first; !date.After(last); date = date.AddDate(0, 0, 1) {
		key := date.Format("2006-01-02")
		for expected < len(cohorts) && cohorts[expected] <= key {
			expected++
		}
		day := OverviewDay{Date: key, Status: "missing", Expected: int64(expected), Collected: coverageByDate[key]}
		if day.Collected > 0 {
			day.Status = "complete"
		}
		out.Days = append(out.Days, day)
	}
	// This pure monetary projection uses CNY bill rows, never snapshot totals.
	// It keeps source, model and day USD amounts reconciled to the same cents.
	err = ProjectOverviewBilling(&out)
	return out, err
}

// Stream original decimal strings and integer counters. SQL SUM on SQLite and
// float64 token accumulation would lose precision; the same exact path works
// on the production database and never selects any Claude billing table.
func loadAGYOverviewLines(ctx context.Context, days *gorm.DB, sourceExpr string) (map[overviewSummaryUsageKey]*overviewExactUsage, error) {
	rows, err := days.Joins("JOIN agy_account_daily_usages u ON u.day_id = d.id").
		Select(sourceExpr + " AS source, d.usage_date, u.model, u.cost_cny, u.input_tokens, u.output_tokens, u.cache_read_tokens, u.cache_write_tokens").Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[overviewSummaryUsageKey]*overviewExactUsage{}
	for rows.Next() {
		var source uint64
		var row overviewSummaryUsage
		if err = rows.Scan(&source, &row.UsageDate, &row.Model, &row.CostCNY, &row.InputTokens, &row.OutputTokens, &row.CacheReadTokens, &row.CacheWriteTokens); err != nil {
			return nil, err
		}
		key := overviewSummaryUsageKey{Source: overviewSourceID(source), Date: row.UsageDate, Model: row.Model}
		if result[key] == nil {
			result[key] = &overviewExactUsage{}
		}
		if err = result[key].add(row); err != nil {
			return nil, err
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return result, ctx.Err()
}
