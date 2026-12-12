package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Personal AGY history contains bill data only. Account counts, statuses and
// source labels always come from the latest published personal day preset.
type AGYOverviewDailySummary struct {
	ID                uint64    `gorm:"primaryKey"`
	UserID            uint64    `gorm:"not null;uniqueIndex:idx_agy_overview_daily_user_date,priority:1"`
	UsageDate         string    `gorm:"size:10;not null;uniqueIndex:idx_agy_overview_daily_user_date,priority:2"`
	VisibilityVersion uint64    `gorm:"not null"`
	PayloadJSON       string    `gorm:"type:longtext;not null"`
	GeneratedAt       time.Time `gorm:"not null"`
}

func (AGYOverviewDailySummary) TableName() string { return "agy_overview_daily_summaries" }

type agyOverviewDailySource struct {
	Expected  int64                  `json:"expected"`
	Collected int64                  `json:"collected"`
	Rows      []overviewSummaryUsage `json:"rows"`
}

type agyOverviewDailyPayload struct {
	Version int                                `json:"version"`
	Sources map[string]*agyOverviewDailySource `json:"sources"`
}

type agyOverviewDailyHistory map[string]*agyOverviewDailyPayload

func (h agyOverviewDailyHistory) day(date string) *agyOverviewDailyPayload {
	if h[date] == nil {
		h[date] = &agyOverviewDailyPayload{Version: 1, Sources: make(map[string]*agyOverviewDailySource)}
	}
	return h[date]
}

func (h agyOverviewDailyHistory) source(date, id string) *agyOverviewDailySource {
	day := h.day(date)
	if day.Sources[id] == nil {
		day.Sources[id] = &agyOverviewDailySource{Rows: []overviewSummaryUsage{}}
	}
	return day.Sources[id]
}

func (h agyOverviewDailyHistory) capture(end string, usage map[overviewSummaryUsageKey]*overviewExactUsage, cohorts map[string][]string) error {
	// Even an empty cutoff day marks a complete history build. Other days
	// without successful collection need no row and must never show zero cost.
	h.day(end)
	for key, value := range usage {
		row, err := value.row(key.Date, key.Model)
		if err != nil {
			return err
		}
		source := h.source(key.Date, key.Source)
		source.Rows = append(source.Rows, row)
	}
	for id, dates := range cohorts {
		sort.Strings(dates)
		for date := range h {
			expected := sort.Search(len(dates), func(i int) bool { return dates[i] > date })
			if expected > 0 {
				h.source(date, id).Expected = int64(expected)
			}
		}
	}
	return nil
}

// Marshal before taking publication locks. json.Marshal orders map keys;
// ordering the models as well keeps unchanged dates byte-for-byte identical.
func (h agyOverviewDailyHistory) encode() (map[string]string, error) {
	encoded := make(map[string]string, len(h))
	for date, day := range h {
		for _, source := range day.Sources {
			sort.Slice(source.Rows, func(i, j int) bool { return source.Rows[i].Model < source.Rows[j].Model })
		}
		data, err := json.Marshal(day)
		if err != nil {
			return nil, err
		}
		encoded[date] = string(data)
	}
	return encoded, nil
}

// The caller holds the user lock and has checked both visibility and the
// worker claim. Replace corrected dates and remove obsolete identity data in
// the same transaction as the four presets. Unchanged dates keep generated_at.
func publishAGYOverviewDaily(tx *gorm.DB, user User, encoded map[string]string, generatedAt time.Time) error {
	var existing []AGYOverviewDailySummary
	if err := tx.Where("user_id = ?", user.ID).Find(&existing).Error; err != nil {
		return err
	}
	var obsolete []uint64
	for _, old := range existing {
		payload, ok := encoded[old.UsageDate]
		if !ok {
			obsolete = append(obsolete, old.ID)
		} else if old.VisibilityVersion == user.VisibilityVersion && old.PayloadJSON == payload {
			delete(encoded, old.UsageDate)
		}
	}
	if len(obsolete) > 0 {
		if err := tx.Where("user_id = ? AND id IN ?", user.ID, obsolete).Delete(&AGYOverviewDailySummary{}).Error; err != nil {
			return err
		}
	}
	if len(encoded) == 0 {
		return nil
	}
	updates := make([]AGYOverviewDailySummary, 0, len(encoded))
	for date, payload := range encoded {
		updates = append(updates, AGYOverviewDailySummary{UserID: user.ID, UsageDate: date, VisibilityVersion: user.VisibilityVersion, PayloadJSON: payload, GeneratedAt: generatedAt})
	}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "usage_date"}},
		DoUpdates: clause.AssignmentColumns([]string{"visibility_version", "payload_json", "generated_at"}),
	}).CreateInBatches(&updates, 64).Error
}

// ReadAGYOverviewDailySummary reads one personal billing date from published
// caches. The visibility check, current account snapshot and bill must all
// refer to the same publication, even during membership changes.
func (s *Store) ReadAGYOverviewDailySummary(ctx context.Context, viewerID uint64, rawSources, date string, now time.Time) (AccountsOverview, error) {
	if err := ValidateOverviewRange(date, date, now); err != nil {
		return AccountsOverview{}, err
	}
	available := false
	out := AccountsOverview{StartDate: date, EndDate: date, SummaryAvailable: &available, SummaryPeriod: "date", Sources: []OverviewSource{}, Rows: []DailyUsageRowDTO{}, ModelCosts: []OverviewModelCost{}, Days: []OverviewDay{}}
	options := &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: s.DB.Dialector.Name() != "sqlite"}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scoped := *s
		scoped.DB = tx
		visibility, err := scoped.ResolveVisibility(ctx, viewerID, rawSources)
		if err != nil {
			return err
		}
		current, err := scoped.ReadAGYOverviewSummary(ctx, viewerID, false, "day", now)
		if err != nil {
			return err
		}
		out.Timezone, out.CollectionTime, out.ExchangeRate = current.Timezone, current.CollectionTime, current.ExchangeRate
		out.SummaryRefreshing = current.SummaryRefreshing
		if !*current.SummaryAvailable {
			return nil
		}
		var saved []AGYOverviewDailySummary
		if err = tx.Where("user_id = ? AND usage_date IN ?", viewerID, []string{date, current.EndDate}).
			Where("EXISTS (SELECT 1 FROM users WHERE users.id = ? AND users.visibility_version = agy_overview_daily_summaries.visibility_version)", viewerID).
			Find(&saved).Error; err != nil {
			return err
		}
		var payload agyOverviewDailyPayload
		for _, row := range saved {
			if row.UsageDate == current.EndDate {
				available = true
			}
			if row.UsageDate == date {
				if err := json.Unmarshal([]byte(row.PayloadJSON), &payload); err != nil {
					return err
				}
				if payload.Version != 1 {
					return errors.New("unsupported AGY daily overview version")
				}
			}
		}
		if !available {
			// A legacy day preset can exist before the first history build.
			return nil
		}
		return payload.project(&out, current, visibility)
	}, options)
	return out, err
}

func (p agyOverviewDailyPayload) project(out *AccountsOverview, current AccountsOverview, visibility *UserVisibility) error {
	selected := map[string]bool{"myself": visibility.Self}
	for _, id := range visibility.Sources {
		selected[idString(id)] = true
	}
	out.SummaryGeneratedAt = current.SummaryGeneratedAt
	out.LatestAccountData, out.EarliestDate = current.LatestAccountData, current.EarliestDate
	day := OverviewDay{Date: out.StartDate, Status: "missing"}
	usage := map[overviewSummaryUsageKey]*overviewExactUsage{}
	for _, source := range current.Sources {
		if !visibility.All && !selected[source.ID] {
			continue
		}
		stat := OverviewSource{AccountSource: source.AccountSource, Total: source.Total, Statuses: source.Statuses}
		if bill := p.Sources[source.ID]; bill != nil {
			day.Expected += bill.Expected
			day.Collected += bill.Collected
			if bill.Collected > 0 {
				stat.CostKnown, stat.CollectedDays, stat.TotalCostDays = bill.Collected, bill.Collected, 1
			}
			for _, row := range bill.Rows {
				key := overviewSummaryUsageKey{Source: source.ID, Date: day.Date, Model: row.Model}
				if row.UsageDate != day.Date || usage[key] != nil {
					return errors.New("invalid AGY daily overview row")
				}
				usage[key] = &overviewExactUsage{}
				if err := usage[key].add(row); err != nil {
					return err
				}
			}
		}
		out.Sources = append(out.Sources, stat)
	}
	if day.Collected > 0 {
		day.Status = "complete"
	}
	out.Days = []OverviewDay{day}
	rows, costs, err := periodModelUsage(usage, day.Date, day.Date)
	if err != nil {
		return err
	}
	if err = out.assignOverviewModels(rows, costs); err != nil {
		return err
	}
	return ProjectOverviewBilling(out)
}
