package web

import (
	"database/sql"
	"net/http"
	"runtime"
	"syscall"
	"time"
)

const (
	statsDays = 14
	statsRuns = 20
)

var startedAt = time.Now()

type statsDay struct {
	Day       string `json:"day"`
	CostMicro int64  `json:"cost_usd_micros"`
}

type statsRun struct {
	ID         int64   `json:"id"`
	State      string  `json:"state"`
	DurationMs float64 `json:"duration_ms"`
}

type statsReport struct {
	UptimeSeconds  int64            `json:"uptime_seconds"`
	PeakRSSBytes   int64            `json:"peak_rss_bytes"`
	CPUSeconds     float64          `json:"cpu_seconds"`
	DBBytes        int64            `json:"db_bytes"`
	MonthCostMicro int64            `json:"month_cost_usd_micros"`
	MonthTokens    int64            `json:"month_tokens"`
	Days           []statsDay       `json:"days"`
	Runs           []statsRun       `json:"runs"`
	RunStateCounts map[string]int64 `json:"run_state_counts"`
}

func (s server) stats(r *http.Request) (any, error) {
	now := time.Now().UTC()
	report := statsReport{
		UptimeSeconds:  int64(time.Since(startedAt).Seconds()),
		RunStateCounts: map[string]int64{},
	}
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return nil, err
	}
	report.PeakRSSBytes = int64(usage.Maxrss)
	if runtime.GOOS != "darwin" {
		report.PeakRSSBytes *= 1024
	}
	report.CPUSeconds = float64(usage.Utime.Nano()+usage.Stime.Nano()) / 1e9

	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	if err := s.db.Read.QueryRowContext(r.Context(), `SELECT
				(SELECT page_count * page_size FROM pragma_page_count, pragma_page_size),
				COALESCE(SUM(cost_usd_micros), 0),
				COALESCE(SUM(input_tokens + output_tokens), 0)
			FROM usage_calls WHERE created_at_unix_ms >= ?`, monthStart).
		Scan(&report.DBBytes, &report.MonthCostMicro, &report.MonthTokens); err != nil {
		return nil, err
	}

	firstDay := now.AddDate(0, 0, -statsDays+1).Truncate(24 * time.Hour)
	costs, err := query(r.Context(), s.db, func(rows *sql.Rows, d *statsDay) error {
		return rows.Scan(&d.Day, &d.CostMicro)
	}, `SELECT strftime('%Y-%m-%d', created_at_unix_ms / 1000, 'unixepoch'), SUM(cost_usd_micros)
		FROM usage_calls WHERE created_at_unix_ms >= ? GROUP BY 1`, firstDay.UnixMilli())
	if err != nil {
		return nil, err
	}
	costOf := map[string]int64{}
	for _, d := range costs {
		costOf[d.Day] = d.CostMicro
	}
	for i := range statsDays {
		day := firstDay.AddDate(0, 0, i).Format(time.DateOnly)
		report.Days = append(report.Days, statsDay{day, costOf[day]})
	}

	type stateCount struct {
		state string
		runs  int64
	}
	states, err := query(r.Context(), s.db, func(rows *sql.Rows, c *stateCount) error {
		return rows.Scan(&c.state, &c.runs)
	}, `SELECT state, COUNT(*) FROM runs GROUP BY state`)
	if err != nil {
		return nil, err
	}
	for _, c := range states {
		report.RunStateCounts[c.state] = c.runs
	}

	report.Runs, err = query(r.Context(), s.db, func(rows *sql.Rows, run *statsRun) error {
		return rows.Scan(&run.ID, &run.State, &run.DurationMs)
	}, `SELECT id, state, duration_ms FROM (
			SELECT r.id, r.state,
				COALESCE((SELECT MAX(e.created_at_unix_ms) FROM run_events e WHERE e.run_id = r.id), r.created_at_unix_ms)
					- r.created_at_unix_ms AS duration_ms
			FROM runs r WHERE r.state NOT IN ('queued', 'running', 'awaiting_approval')
			ORDER BY r.id DESC LIMIT ?) ORDER BY id`, statsRuns)
	return report, err
}
