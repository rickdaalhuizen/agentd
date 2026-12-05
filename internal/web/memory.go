package web

import (
	"database/sql"
	"net/http"
	"strings"
	"time"

	"github.com/rickdaalhuizen/agentd/internal/tool"
)

type memoryNote struct {
	ID            int64  `json:"id"`
	Path          string `json:"path"`
	Body          string `json:"body"`
	Source        string `json:"source"`
	UpdatedUnixMs int64  `json:"updated_at_unix_ms"`
}

func (s server) listMemory(r *http.Request) (any, error) {
	where, args := "", []any{}
	if words := strings.Fields(r.URL.Query().Get("q")); len(words) > 0 {
		for i, word := range words {
			words[i] = `"` + strings.ReplaceAll(word, `"`, `""`) + `"*`
		}
		where = `WHERE id IN (SELECT rowid FROM memory_fts WHERE memory_fts MATCH ?)`
		args = append(args, strings.Join(words, " "))
	}
	list, err := query(r.Context(), s.db, func(rows *sql.Rows, n *memoryNote) error {
		return rows.Scan(&n.ID, &n.Path, &n.Body, &n.Source, &n.UpdatedUnixMs)
	}, `SELECT id, path, body, source, updated_at_unix_ms FROM memory_notes `+where+` ORDER BY path`, args...)
	return list, err
}

func (s server) saveMemory(r *http.Request) (any, error) {
	in, err := decode[struct {
		Path string `json:"path"`
		Body string `json:"body"`
	}](r)
	if err != nil {
		return nil, err
	}
	if !tool.ValidNotePath(in.Path) || len(in.Body) > tool.MaxNoteBytes {
		return nil, badRequest("a note path looks like /memories/name.md and a note holds at most 16 KiB")
	}
	if _, err := s.db.Write.ExecContext(r.Context(), `INSERT INTO memory_notes (path, body, source, updated_at_unix_ms) VALUES (?, ?, 'owner', ?)
		ON CONFLICT(path) DO UPDATE SET body = excluded.body, source = excluded.source, updated_at_unix_ms = excluded.updated_at_unix_ms`,
		in.Path, in.Body, time.Now().UnixMilli()); err != nil {
		return nil, err
	}
	return nil, nil
}

func (s server) deleteMemory(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return nil, execOne(r.Context(), s.db, `DELETE FROM memory_notes WHERE id = ?`, id)
}
