package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/rickdaalhuizen/agentd/internal/outlook"
	"github.com/rickdaalhuizen/agentd/internal/run"
	"github.com/rickdaalhuizen/agentd/internal/store"
	"github.com/rickdaalhuizen/agentd/internal/vault"
)

const (
	tokenHashSetting = "auth_token_sha256"
	tokenBytes       = 32
	threadLimit      = 100
)

type server struct {
	db     *store.DB
	vault  *vault.Vault
	engine *run.Engine
	mail   *outlook.Service
}

// New returns the API token only on the start that creates it. Later starts return "".
func New(ctx context.Context, db *store.DB, v *vault.Vault, engine *run.Engine, mail *outlook.Service, noAuth bool) (http.Handler, string, error) {
	token := ""
	tokenHash, err := db.Setting(ctx, tokenHashSetting)
	if errors.Is(err, sql.ErrNoRows) {
		secret := make([]byte, tokenBytes)
		rand.Read(secret)
		token = hex.EncodeToString(secret)
		tokenHash = hashToken(token)
		err = db.SetSetting(ctx, tokenHashSetting, tokenHash)
	}
	if err != nil {
		return nil, "", err
	}
	s := server{db, v, engine, mail}
	api := http.NewServeMux()
	for pattern, h := range map[string]handler{
		"GET /api/messages":                 s.listMessages,
		"POST /api/messages":                s.postMessage,
		"POST /api/messages/clear":          s.clearMessages,
		"POST /api/runs/{id}/cancel":        s.cancelRun,
		"GET /api/approvals":                s.listApprovals,
		"POST /api/approvals/{id}/decision": s.decideApproval,
		"GET /api/schedules":                s.listSchedules,
		"POST /api/schedules/{id}/run":      s.runSchedule,
		"POST /api/schedules/{id}/resume":   s.resumeSchedule,
		"POST /api/schedules/{id}/cancel":   s.cancelSchedule,
		"GET /api/memory":                   s.listMemory,
		"POST /api/memory":                  s.saveMemory,
		"POST /api/memory/{id}/delete":      s.deleteMemory,
		"GET /api/stats":                    s.stats,
		"PUT /api/credentials/{name}":       s.putCredential,
		"GET /api/outlook":                  s.outlookStatus,
		"POST /api/outlook/connect":         s.outlookConnect,
	} {
		api.Handle(pattern, h)
	}
	api.HandleFunc("GET /api/runs/{id}/events", s.streamEvents)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", s.status)
	if noAuth {
		mux.Handle("/api/", api)
	} else {
		mux.Handle("/api/", requireToken(tokenHash, api))
	}
	return refuseOtherSites(mux), token, nil
}

// The origin check compares Origin with Host, so a foreign name that resolves to 127.0.0.1 passes it. The host check refuses that name.
func refuseOtherSites(next http.Handler) http.Handler {
	sameOrigin := http.NewCrossOriginProtection().Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil || (host != "127.0.0.1" && host != "localhost") {
			http.Error(w, "the Host header must be 127.0.0.1 or localhost with a port", http.StatusForbidden)
			return
		}
		sameOrigin.ServeHTTP(w, r)
	})
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func requireToken(tokenHash string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(hashToken(token)), []byte(tokenHash)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "send the header Authorization: Bearer <API token>", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// A nil value answers 204.
type handler func(*http.Request) (any, error)

type badRequest string

func (b badRequest) Error() string { return string(b) }

var errRunActive = errors.New("a run is active")

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	value, err := h(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if value == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("web: writing a response: %v", err)
	}
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := errors.AsType[badRequest](err); ok {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	switch {
	case errors.Is(err, outlook.ErrNoClientID):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, run.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, run.ErrFinished), errors.Is(err, run.ErrNotPending), errors.Is(err, outlook.ErrPending), errors.Is(err, errRunActive):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		log.Printf("web: %s %s: %v", r.Method, r.URL.Path, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, badRequest("the id is not a number")
	}
	return id, nil
}

func decode[T any](r *http.Request) (T, error) {
	var body T
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return body, badRequest("invalid JSON: " + err.Error())
	}
	return body, nil
}

func query[T any](ctx context.Context, db *store.DB, scan func(*sql.Rows, *T) error, text string, args ...any) ([]T, error) {
	rows, err := db.Read.QueryContext(ctx, text, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []T{}
	for rows.Next() {
		var item T
		if err := scan(rows, &item); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

// execOne returns sql.ErrNoRows when the statement changed nothing.
func execOne(ctx context.Context, db *store.DB, text string, args ...any) error {
	res, err := db.Write.ExecContext(ctx, text, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return sql.ErrNoRows
}

func (s server) status(w http.ResponseWriter, r *http.Request) {
	var sqliteVersion, journalMode string
	var schemaVersion int
	if err := s.db.Read.QueryRowContext(r.Context(), `SELECT sqlite_version(),
		(SELECT user_version FROM pragma_user_version),
		(SELECT journal_mode FROM pragma_journal_mode)`).Scan(&sqliteVersion, &schemaVersion, &journalMode); err != nil {
		writeError(w, r, err)
		return
	}
	fmt.Fprintf(w, "agentd is running\nsqlite: %s\nschema_version: %d\njournal_mode: %s\n",
		sqliteVersion, schemaVersion, journalMode)
}

type message struct {
	Role  string `json:"role"`
	Body  string `json:"body"`
	RunID int64  `json:"run_id"`
}

func (s server) listMessages(r *http.Request) (any, error) {
	thread, err := query(r.Context(), s.db, func(rows *sql.Rows, m *message) error {
		return rows.Scan(&m.Role, &m.Body, &m.RunID)
	}, `SELECT role, body, run_id FROM (
			SELECT m.task_id, m.id, m.role, m.body,
				(SELECT MAX(r.id) FROM runs r WHERE r.task_id = m.task_id) AS run_id
			FROM messages m ORDER BY m.task_id DESC, m.id DESC LIMIT ?)
		ORDER BY task_id, id`, threadLimit)
	return thread, err
}

func (s server) postMessage(r *http.Request) (any, error) {
	in, err := decode[struct {
		Body string `json:"body"`
	}](r)
	if err != nil {
		return nil, err
	}
	if in.Body == "" {
		return nil, badRequest("body is empty")
	}
	runID, err := s.engine.Submit(r.Context(), in.Body)
	if err != nil {
		return nil, err
	}
	return map[string]int64{"run_id": runID}, nil
}

func (s server) clearMessages(r *http.Request) (any, error) {
	err := s.db.Tx(r.Context(), func(tx *sql.Tx) error {
		var active bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS (SELECT 1 FROM runs WHERE state IN ('queued', 'running', 'awaiting_approval'))`).Scan(&active); err != nil {
			return err
		}
		if active {
			return errRunActive
		}
		_, err := tx.ExecContext(r.Context(), `DELETE FROM messages; DELETE FROM run_events; DELETE FROM approvals`)
		return err
	})
	return nil, err
}

func (s server) streamEvents(w http.ResponseWriter, r *http.Request) {
	runID, err := pathID(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	var afterSeq int64
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		if afterSeq, err = strconv.ParseInt(last, 10, 64); err != nil {
			writeError(w, r, badRequest("Last-Event-ID is not a number"))
			return
		}
	}
	response := http.NewResponseController(w)
	for streaming := false; ; streaming = true {
		changed := s.engine.Changed()
		events, state, err := s.engine.Events(r.Context(), runID, afterSeq)
		if err != nil && streaming {
			log.Printf("web: events of run %d: %v", runID, err)
			return
		}
		if err != nil {
			writeError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		for _, event := range events {
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", event.Seq, event.Kind, event.Payload)
			afterSeq = event.Seq
		}
		if response.Flush() != nil || state.Terminal() {
			return
		}
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		}
	}
}

func (s server) cancelRun(r *http.Request) (any, error) {
	runID, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return nil, s.engine.Cancel(r.Context(), runID)
}

func (s server) listApprovals(r *http.Request) (any, error) {
	return s.engine.Pending(r.Context())
}

func (s server) decideApproval(r *http.Request) (any, error) {
	approvalID, err := pathID(r)
	if err != nil {
		return nil, err
	}
	in, err := decode[struct {
		Decision string `json:"decision"`
	}](r)
	if err != nil {
		return nil, err
	}
	if in.Decision != "approve" && in.Decision != "deny" {
		return nil, badRequest(`decision must be "approve" or "deny"`)
	}
	return nil, s.engine.Decide(r.Context(), approvalID, in.Decision == "approve")
}

func (s server) putCredential(r *http.Request) (any, error) {
	in, err := decode[struct {
		AllowedHost string `json:"allowed_host"`
		Secret      string `json:"secret"`
	}](r)
	if err != nil {
		return nil, err
	}
	if in.AllowedHost == "" || in.Secret == "" {
		return nil, badRequest("allowed_host and secret are required")
	}
	return nil, s.vault.SaveCredential(r.Context(), s.db, r.PathValue("name"), in.AllowedHost, in.Secret)
}

func (s server) outlookStatus(r *http.Request) (any, error) {
	return s.mail.Status(r.Context())
}

func (s server) outlookConnect(r *http.Request) (any, error) {
	return s.mail.Start(r.Context())
}
