package testkit

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/rickdaalhuizen/agentd/internal/config"
	"github.com/rickdaalhuizen/agentd/internal/run"
	"github.com/rickdaalhuizen/agentd/internal/store"
	"github.com/rickdaalhuizen/agentd/internal/tool"
	"github.com/rickdaalhuizen/agentd/internal/vault"
)

const Model = "qwen-plus"

func Open(t *testing.T) (*store.DB, *vault.Vault) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "agentd.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	v, err := vault.Load(filepath.Join(dir, "vault.key"))
	if err != nil {
		t.Fatalf("vault.Load: %v", err)
	}
	return db, v
}

func SaveCredential(t *testing.T, db *store.DB, v *vault.Vault, name, allowedHost, secret string) {
	t.Helper()
	if err := v.SaveCredential(t.Context(), db, name, allowedHost, secret); err != nil {
		t.Fatal(err)
	}
}

func Config(providerURL string) config.Config {
	return config.Config{
		OpenAIBaseURL:      providerURL,
		OpenAIModel:        Model,
		TaskCapMicros:      2_000_000,
		MonthlyLimitMicros: 20_000_000,
	}
}

func Fixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func StartEngine(t *testing.T, db *store.DB, v *vault.Vault, cfg config.Config, tools ...tool.Tool) *run.Engine {
	t.Helper()
	engine := run.New(db, v, cfg, tools...)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		engine.Work(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	return engine
}

func Provider(t *testing.T, status int, body []byte) (url string, requestHeaders func() []http.Header) {
	t.Helper()
	var mu sync.Mutex
	var headers []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header)
		mu.Unlock()
		w.WriteHeader(status)
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []http.Header {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(headers)
	}
}

func ScriptedProvider(t *testing.T, streams ...[]byte) (url string, requestBodies func() [][]byte) {
	t.Helper()
	var mu sync.Mutex
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request body: %v", err)
		}
		mu.Lock()
		bodies = append(bodies, body)
		stream := streams[min(len(bodies), len(streams))-1]
		mu.Unlock()
		w.Write(stream)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() [][]byte {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}
}

func Before(t *testing.T, stream []byte, marker string) []byte {
	t.Helper()
	head, _, found := bytes.Cut(stream, []byte(marker))
	if !found {
		t.Fatalf("the stream has no %q", marker)
	}
	return head
}

func Swap(t *testing.T, stream []byte, published, other string) []byte {
	t.Helper()
	if !bytes.Contains(stream, []byte(published)) {
		t.Fatalf("the stream has no %q", published)
	}
	return bytes.Replace(stream, []byte(published), []byte(other), 1)
}

func PausingProvider(t *testing.T, stream []byte) (url string, release func()) {
	t.Helper()
	start := bytes.Index(stream, []byte(`"content":"我是"`))
	if start < 0 {
		t.Fatal("the stream has no first text delta")
	}
	end := bytes.Index(stream[start:], []byte("\n\n"))
	if end < 0 {
		t.Fatal("the first text delta is not a complete event")
	}
	throughFirst, afterFirst := stream[:start+end+2], stream[start+end+2:]
	released := make(chan struct{})
	release = sync.OnceFunc(func() { close(released) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(throughFirst)
		http.NewResponseController(w).Flush()
		select {
		case <-released:
		case <-r.Context().Done():
			return
		}
		w.Write(afterFirst)
	}))
	t.Cleanup(func() {
		release()
		srv.Close()
	})
	return srv.URL, release
}
