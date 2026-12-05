package web_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rickdaalhuizen/agentd/internal/fetch"
	"github.com/rickdaalhuizen/agentd/internal/oauth"
	"github.com/rickdaalhuizen/agentd/internal/outlook"
	"github.com/rickdaalhuizen/agentd/internal/run"
	"github.com/rickdaalhuizen/agentd/internal/store"
	"github.com/rickdaalhuizen/agentd/internal/testkit"
	"github.com/rickdaalhuizen/agentd/internal/tool"
	"github.com/rickdaalhuizen/agentd/internal/vault"
	"github.com/rickdaalhuizen/agentd/internal/web"
)

const unusedProviderURL = "http://127.0.0.1"

type app struct {
	url, token string
	client     *http.Client
	db         *store.DB
	vault      *vault.Vault
	engine     *run.Engine
	mail       *outlook.Service
}

func anonymous() *http.Client {
	return &http.Client{Timeout: 10 * time.Second}
}

type authorization struct{ value string }

func (a authorization) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", a.value)
	return http.DefaultTransport.RoundTrip(req)
}

func authorized(value string) *http.Client {
	client := anonymous()
	client.Transport = authorization{value}
	return client
}

func start(t *testing.T, providerURL string, tools ...tool.Tool) app {
	t.Helper()
	db, v := testkit.Open(t)
	engine := testkit.StartEngine(t, db, v, testkit.Config(providerURL), tools...)
	return serve(t, db, v, engine, outlook.New(db, v, oauth.Client{}, fetch.Client{}))
}

func serve(t *testing.T, db *store.DB, v *vault.Vault, engine *run.Engine, mail *outlook.Service) app {
	t.Helper()
	handler, token, err := web.New(context.Background(), db, v, engine, mail, false)
	if err != nil {
		t.Fatalf("web.New: %v", err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return app{srv.URL, token, authorized("Bearer " + token), db, v, engine, mail}
}

func request(t *testing.T, client *http.Client, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return resp.StatusCode, string(got)
}

func TestTheAPITokenIsIssuedOnlyOnTheFirstStart(t *testing.T) {
	a := start(t, unusedProviderURL)

	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(a.token) {
		t.Errorf("first start returned a token of %d characters, want 256 bits as 64 hex characters", len(a.token))
	}

	restarted, token, err := web.New(context.Background(), a.db, a.vault, a.engine, a.mail, false)
	if err != nil {
		t.Fatalf("second web.New: %v", err)
	}
	if token != "" {
		t.Error("second start issued a token again")
	}
	srv := httptest.NewServer(restarted)
	defer srv.Close()
	if status, _ := request(t, a.client, "GET", srv.URL+"/api/messages", ""); status != http.StatusOK {
		t.Errorf("GET /api/messages with the first token after a restart = %d, want 200", status)
	}
}

func TestTheAPIOpensWithoutATokenOnlyWhenAuthIsOff(t *testing.T) {
	for _, noAuth := range []bool{false, true} {
		db, v := testkit.Open(t)
		engine := testkit.StartEngine(t, db, v, testkit.Config(unusedProviderURL))
		handler, _, err := web.New(context.Background(), db, v, engine, outlook.New(db, v, oauth.Client{}, fetch.Client{}), noAuth)
		if err != nil {
			t.Fatalf("web.New: %v", err)
		}
		srv := httptest.NewServer(handler)
		defer srv.Close()

		want := http.StatusUnauthorized
		if noAuth {
			want = http.StatusOK
		}
		if status, body := request(t, anonymous(), "GET", srv.URL+"/api/messages", ""); status != want {
			t.Errorf("noAuth=%v: GET /api/messages without a token = %d %s, want %d", noAuth, status, body, want)
		}
	}
}

func TestAnotherWebsiteCannotUseTheAPIWithAuthOff(t *testing.T) {
	db, v := testkit.Open(t)
	engine := testkit.StartEngine(t, db, v, testkit.Config(unusedProviderURL))
	handler, _, err := web.New(context.Background(), db, v, engine, outlook.New(db, v, oauth.Client{}, fetch.Client{}), true)
	if err != nil {
		t.Fatalf("web.New: %v", err)
	}
	for name, c := range map[string]struct {
		method, host, origin string
		refused              bool
	}{
		"curl on 127.0.0.1":                {"POST", "127.0.0.1:8787", "", false},
		"curl on localhost":                {"POST", "localhost:8787", "", false},
		"form post from a website":         {"POST", "127.0.0.1:8787", "http://evil.example", true},
		"write from a name rebound to us":  {"POST", "evil.example:8787", "http://evil.example:8787", true},
		"read from a name rebound to us":   {"GET", "evil.example:8787", "", true},
		"a name that starts like loopback": {"GET", "127.0.0.1.evil.example:8787", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, "/api/memory", strings.NewReader(`{}`))
			req.Host = c.host
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if refused := resp.Code == http.StatusForbidden; refused != c.refused {
				t.Errorf("status %d %s, want refused=%v", resp.Code, resp.Body, c.refused)
			}
		})
	}
}

const outlookDeviceJSON = `{"device_code":"DEV-1","user_code":"ABCD-1234","verification_uri":"https://microsoft.com/devicelogin","expires_in":900,"interval":1}`

func outlookApp(t *testing.T, login oauth.Client) app {
	t.Helper()
	db, v := testkit.Open(t)
	engine := testkit.StartEngine(t, db, v, testkit.Config(unusedProviderURL))
	return serve(t, db, v, engine, outlook.New(db, v, login, fetch.Client{}))
}

func TestOutlookStatusIsNotConnectedBeforeSignIn(t *testing.T) {
	a := outlookApp(t, oauth.Client{ClientID: "test-client"})

	status, body := request(t, a.client, "GET", a.url+"/api/outlook", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/outlook = %d %s, want 200", status, body)
	}
	var st outlook.Status
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if st.Connected || st.Pending {
		t.Errorf("status = %+v, want neither connected nor pending", st)
	}
}

func TestOutlookConnectWithoutClientIDIsBadRequest(t *testing.T) {
	a := outlookApp(t, oauth.Client{})

	if status, body := request(t, a.client, "POST", a.url+"/api/outlook/connect", ""); status != http.StatusBadRequest {
		t.Errorf("POST /api/outlook/connect = %d %s, want 400", status, body)
	}
}

func TestOutlookConnectWhilePendingIsConflict(t *testing.T) {
	login := testkit.MicrosoftLogin(t, []byte(outlookDeviceJSON),
		[]testkit.Reply{{Status: http.StatusBadRequest, Body: []byte(`{"error":"authorization_pending"}`)}}, testkit.Reply{})
	a := outlookApp(t, login)

	status, body := request(t, a.client, "POST", a.url+"/api/outlook/connect", "")
	if status != http.StatusOK {
		t.Fatalf("first connect = %d %s, want 200", status, body)
	}
	var st outlook.Status
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if st.UserCode != "ABCD-1234" {
		t.Errorf("user code = %q, want ABCD-1234", st.UserCode)
	}
	if status, body := request(t, a.client, "POST", a.url+"/api/outlook/connect", ""); status != http.StatusConflict {
		t.Errorf("second connect = %d %s, want 409", status, body)
	}
}

func TestOnlyTheTokenOpensTheAPI(t *testing.T) {
	a := start(t, unusedProviderURL)

	for _, route := range []struct{ method, path string }{
		{"GET", "/api/messages"},
		{"POST", "/api/messages"},
		{"GET", "/api/runs/1/events"},
		{"POST", "/api/runs/1/cancel"},
		{"PUT", "/api/credentials/openai"},
	} {
		if status, _ := request(t, anonymous(), route.method, a.url+route.path, `{}`); status != http.StatusUnauthorized {
			t.Errorf("%s %s without a token = %d, want 401", route.method, route.path, status)
		}
	}

	for name, value := range map[string]string{
		"a wrong token":    "Bearer " + strings.Repeat("0", 64),
		"an empty token":   "Bearer ",
		"the wrong scheme": "Basic " + a.token,
		"the token alone":  a.token,
	} {
		if status, _ := request(t, authorized(value), "GET", a.url+"/api/messages", ""); status != http.StatusUnauthorized {
			t.Errorf("GET /api/messages with %s = %d, want 401", name, status)
		}
	}

	if status, _ := request(t, a.client, "GET", a.url+"/", ""); status != http.StatusNotFound {
		t.Errorf("GET / = %d, want 404", status)
	}

	status, body := request(t, anonymous(), "GET", a.url+"/status", "")
	if status != http.StatusOK {
		t.Fatalf("GET /status = %d, want 200", status)
	}
	for _, want := range []string{"journal_mode: wal", "schema_version: 5"} {
		if !strings.Contains(body, want) {
			t.Errorf("status page does not show %q:\n%s", want, body)
		}
	}
}

func TestARunStreamsLiveAndReplaysAfterLastEventID(t *testing.T) {
	providerURL, release := testkit.PausingProvider(t, testkit.Fixture(t, "openai_basic.sse"))
	a := start(t, providerURL)
	golden := testkit.Fixture(t, "run_basic.golden.sse")

	if status, body := request(t, a.client, "PUT", a.url+"/api/credentials/openai",
		`{"allowed_host":"127.0.0.1","secret":"sk-test-key"}`); status != http.StatusNoContent {
		t.Fatalf("saving the key = %d %s, want 204", status, body)
	}

	status, body := request(t, a.client, "POST", a.url+"/api/messages", `{"body":"Hello"}`)
	var posted struct {
		RunID int64 `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(body), &posted); err != nil || status != http.StatusOK || posted.RunID != 1 {
		t.Fatalf("POST /api/messages = %d %s, want 200 with run_id 1", status, body)
	}

	live, err := a.client.Get(a.url + "/api/runs/1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Body.Close()
	if got := live.Header.Get("Content-Type"); live.StatusCode != http.StatusOK || got != "text/event-stream" {
		t.Fatalf("GET events = %d %s, want 200 text/event-stream", live.StatusCode, got)
	}
	reader := bufio.NewReader(live.Body)
	var received []byte
	for !bytes.HasSuffix(received, []byte("data: {\"text\":\"我是\"}\n\n")) {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("no first delta while the provider is still paused: %v after %q", err, received)
		}
		received = append(received, line...)
	}
	release()
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("reading the rest of the stream: %v", err)
	}
	if received = append(received, rest...); !bytes.Equal(received, golden) {
		t.Errorf("live stream =\n%s\nwant\n%s", received, golden)
	}

	replayRequest, err := http.NewRequest("GET", a.url+"/api/runs/1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	replayRequest.Header.Set("Last-Event-ID", "2")
	replay, err := a.client.Do(replayRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Body.Close()
	replayed, err := io.ReadAll(replay.Body)
	if err != nil {
		t.Fatal(err)
	}
	if want := golden[bytes.Index(golden, []byte("id: 3\n")):]; !bytes.Equal(replayed, want) {
		t.Errorf("replay after Last-Event-ID 2 =\n%s\nwant\n%s", replayed, want)
	}

	if status, _ := request(t, a.client, "GET", a.url+"/api/runs/999/events", ""); status != http.StatusNotFound {
		t.Errorf("events of an unknown run = %d, want 404", status)
	}

	type message struct {
		Role  string `json:"role"`
		Body  string `json:"body"`
		RunID int64  `json:"run_id"`
	}
	var thread []message
	status, body = request(t, a.client, "GET", a.url+"/api/messages", "")
	if err := json.Unmarshal([]byte(body), &thread); err != nil || status != http.StatusOK {
		t.Fatalf("GET /api/messages = %d %s (%v)", status, body, err)
	}
	if want := []message{{"user", "Hello", 1}, {"assistant", "我是来自阿里云的大规模语言模型，我叫千问。", 1}}; !slices.Equal(thread, want) {
		t.Errorf("thread = %+v, want %+v", thread, want)
	}
}

func TestAnEmptyThreadIsAnEmptyListAndAnEmptyMessageIsRejected(t *testing.T) {
	a := start(t, unusedProviderURL)

	if status, body := request(t, a.client, "GET", a.url+"/api/messages", ""); status != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Errorf("GET /api/messages on an empty thread = %d %s, want 200 []", status, body)
	}
	if status, _ := request(t, a.client, "POST", a.url+"/api/messages", `{"body":""}`); status != http.StatusBadRequest {
		t.Errorf("POST /api/messages with an empty body = %d, want 400", status)
	}
}

func seedRun(t *testing.T, a app, state string) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO tasks (id, goal, status, cap_usd_micros, created_at_unix_ms) VALUES (1, 'g', 'open', 0, 1)`,
		`INSERT INTO messages (task_id, role, body, created_at_unix_ms) VALUES (1, 'user', 'hi', 1)`,
		`INSERT INTO runs (id, task_id, state, created_at_unix_ms) VALUES (1, 1, '` + state + `', 1)`,
		`INSERT INTO run_events (run_id, seq, kind, payload_json, created_at_unix_ms) VALUES (1, 1, 'text', '{}', 1)`,
		`INSERT INTO usage_calls (run_id, provider, model, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens,
			reserved_usd_micros, cost_usd_micros, created_at_unix_ms) VALUES (1, 'p', 'm', 1, 0, 0, 1, 7, 7, 1)`,
	} {
		if _, err := a.db.Write.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func count(t *testing.T, a app, table string) int {
	t.Helper()
	var n int
	if err := a.db.Read.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestClearingTheChatKeepsTheSpendLedger(t *testing.T) {
	a := start(t, unusedProviderURL)
	seedRun(t, a, "succeeded")

	if status, body := request(t, a.client, "POST", a.url+"/api/messages/clear", ""); status != http.StatusNoContent {
		t.Fatalf("clear = %d %s, want 204", status, body)
	}
	for _, table := range []string{"messages", "run_events", "approvals"} {
		if n := count(t, a, table); n != 0 {
			t.Errorf("%s has %d rows after clear, want 0", table, n)
		}
	}
	if n := count(t, a, "usage_calls"); n != 1 {
		t.Errorf("usage_calls has %d rows after clear, want 1", n)
	}
}

func TestTheChatCannotBeClearedWhileARunIsActive(t *testing.T) {
	for _, state := range []string{"queued", "running", "awaiting_approval"} {
		t.Run(state, func(t *testing.T) {
			a := start(t, unusedProviderURL)
			seedRun(t, a, state)

			if status, _ := request(t, a.client, "POST", a.url+"/api/messages/clear", ""); status != http.StatusConflict {
				t.Errorf("clear during %s = %d, want 409", state, status)
			}
			if n := count(t, a, "messages"); n != 1 {
				t.Errorf("messages has %d rows, want 1", n)
			}
		})
	}
}

func TestSavingACredentialTwiceKeepsOneSealedRow(t *testing.T) {
	a := start(t, unusedProviderURL)
	put := func(host, secret string) (int, string) {
		return request(t, a.client, "PUT", a.url+"/api/credentials/openai",
			`{"allowed_host":"`+host+`","secret":"`+secret+`"}`)
	}

	for _, secret := range []string{"sk-test-first", "sk-test-second"} {
		if status, body := put("api.openai.com", secret); status != http.StatusNoContent || body != "" {
			t.Fatalf("PUT credential = %d %q, want 204 with no body", status, body)
		}
	}

	rows, err := a.db.Read.Query(`SELECT allowed_host, nonce, ciphertext FROM credentials WHERE name = 'openai'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	saved := 0
	for rows.Next() {
		saved++
		var host string
		var nonce, ciphertext []byte
		if err := rows.Scan(&host, &nonce, &ciphertext); err != nil {
			t.Fatal(err)
		}
		if host != "api.openai.com" {
			t.Errorf("allowed_host = %q, want api.openai.com", host)
		}
		if bytes.Contains(ciphertext, []byte("sk-test-second")) {
			t.Error("the credentials table holds the secret in plaintext")
		}
		if secret, err := a.vault.Open(nonce, ciphertext); err != nil || string(secret) != "sk-test-second" {
			t.Errorf("vault opens the saved credential to %q, %v, want sk-test-second", secret, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if saved != 1 {
		t.Errorf("%d openai credentials after two saves, want 1", saved)
	}

	if status, _ := put("api.openai.com", ""); status != http.StatusBadRequest {
		t.Errorf("PUT credential with an empty secret = %d, want 400", status)
	}
	if status, _ := put("", "sk-test-third"); status != http.StatusBadRequest {
		t.Errorf("PUT credential with an empty host = %d, want 400", status)
	}
}
