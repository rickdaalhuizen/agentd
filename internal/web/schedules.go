package web

import (
	"database/sql"
	"net/http"
	"time"
)

type schedule struct {
	ID            int64  `json:"id"`
	Goal          string `json:"goal"`
	Cron          string `json:"cron"`
	TimeZone      string `json:"time_zone"`
	NextRunUnixMs int64  `json:"next_run_at_unix_ms"`
	SkippedCount  int64  `json:"skipped_count"`
	PausedUnixMs  *int64 `json:"paused_at_unix_ms"`
}

func (s server) listSchedules(r *http.Request) (any, error) {
	list, err := query(r.Context(), s.db, func(rows *sql.Rows, s *schedule) error {
		return rows.Scan(&s.ID, &s.Goal, &s.Cron, &s.TimeZone, &s.NextRunUnixMs, &s.SkippedCount, &s.PausedUnixMs)
	}, `SELECT id, goal, cron, time_zone, next_run_at_unix_ms, skipped_count, paused_at_unix_ms
		FROM schedules WHERE enabled = 1 ORDER BY id`)
	return list, err
}

func (s server) runSchedule(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	runID, err := s.engine.RunSchedule(r.Context(), id)
	if err != nil {
		return nil, err
	}
	return map[string]int64{"run_id": runID}, nil
}

func (s server) resumeSchedule(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return nil, s.engine.ResumeSchedule(r.Context(), id, time.Now())
}

func (s server) cancelSchedule(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return nil, execOne(r.Context(), s.db, `UPDATE schedules SET enabled = 0 WHERE id = ? AND enabled = 1`, id)
}
