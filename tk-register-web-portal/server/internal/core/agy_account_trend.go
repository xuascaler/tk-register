package core

import (
	"context"
	"gorm.io/gorm"
	"time"
)

// These methods are internal: callers must first check owner/admin access.
func (s *Store) agyAccountSnapshotQuery(ctx context.Context, accountID uint64, days int) (*gorm.DB, error) {
	if days != 7 && days != 30 && days != 90 {
		return nil, validationErrorf("select 7, 30, or 90 days")
	}
	var account AGYSyncedAccount
	if err := s.DB.WithContext(ctx).First(&account, accountID).Error; err != nil {
		return nil, err
	}
	return s.DB.WithContext(ctx).Model(&AGYAccountSnapshot{}).Where("account_id = ? AND identity_key = ? AND collected_at >= ?", accountID, account.IdentityKey, time.Now().UTC().AddDate(0, 0, -days)), nil
}

// Page one contains the newest observations, displayed chronologically within
// each page. Historical observations are never deleted or rewritten for charts.
func (s *Store) AGYAccountSnapshotPage(ctx context.Context, accountID uint64, days, page, pageSize int) (AccountSnapshotPage, error) {
	out := AccountSnapshotPage{Items: []AccountSnapshotDTO{}, Page: page, PageSize: pageSize}
	if page < 1 || page > 100000 || pageSize < 1 || pageSize > 100 {
		return out, validationErrorf("page must be 1–100000 and page_size must be 1–100")
	}
	query, err := s.agyAccountSnapshotQuery(ctx, accountID, days)
	if err != nil {
		return out, err
	}
	if err = query.Count(&out.Total).Error; err != nil {
		return out, err
	}
	var rows []AGYAccountSnapshot
	if err = query.Order("collected_at DESC, id DESC").Offset((page - 1) * pageSize).Limit(pageSize).Find(&rows).Error; err != nil {
		return out, err
	}
	rate, err := s.ExchangeRate(ctx)
	if err != nil {
		return out, err
	}
	for i := len(rows) - 1; i >= 0; i-- {
		out.Items = append(out.Items, agySnapshotDTO(rows[i], rate))
	}
	return out, nil
}

// AccountTrend streams only the required columns and keeps bounded working
// buffers. Each metric is segmented BEFORE reduction so missing values, long
// collection gaps and counter resets never become a fabricated connecting line.
func (s *Store) AGYAccountTrend(ctx context.Context, accountID uint64, days, intervalSeconds int) (AccountTrendData, error) {
	out := AccountTrendData{Trend: map[string][][]AccountTrendPoint{}}
	if intervalSeconds < 60 || intervalSeconds > 604800 {
		return out, validationErrorf("invalid collection interval")
	}
	query, err := s.agyAccountSnapshotQuery(ctx, accountID, days)
	if err != nil {
		return out, err
	}
	legacyInterval := intervalSeconds
	// Resolve configuration before opening the streaming cursor: no nested SQL
	// queries while it holds a connection (including single-connection pools).
	rate, err := s.ExchangeRate(ctx)
	if err != nil {
		return out, err
	}
	rows, err := query.Select("id, collected_at, cost_total, currency, input_tokens_total, output_tokens_total, collection_interval_seconds").Order("collected_at ASC, id ASC").Rows()
	if err != nil {
		return out, err
	}
	defer rows.Close()
	metrics := []string{"cost_total_usd", "input_tokens_total", "output_tokens_total"}
	series := make([]trendAccumulator, len(metrics))
	for rows.Next() {
		var row AGYAccountSnapshot
		if err = s.DB.ScanRows(rows, &row); err != nil {
			return out, err
		}
		out.SnapshotCount++
		cadence := legacyInterval
		if row.CollectionIntervalSeconds != nil && *row.CollectionIntervalSeconds >= 60 && *row.CollectionIntervalSeconds <= 604800 {
			cadence = *row.CollectionIntervalSeconds
		}
		gap := time.Duration(cadence) * time.Second * 5 / 2
		values := []*float64{agySnapshotDTO(row, rate).CostTotalUSD, tokenTrendValue(row.InputTokensTotal), tokenTrendValue(row.OutputTokensTotal)}
		for i, value := range values {
			series[i].add(row.ID, row.CollectedAt, value, gap)
		}
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	for i, metric := range metrics {
		series[i].reduce(accountTrendPointLimit)
		if series[i].segments == nil {
			series[i].segments = [][]AccountTrendPoint{}
		}
		out.Trend[metric] = series[i].segments
		out.Reduced = out.Reduced || series[i].reduced
	}
	return out, nil
}
