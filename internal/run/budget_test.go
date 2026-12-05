package run_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/rickdaalhuizen/agentd/internal/budget"
	"github.com/rickdaalhuizen/agentd/internal/run"
	"github.com/rickdaalhuizen/agentd/internal/testkit"
)

func TestARunStopsBeforeTheCallThatCouldPassACap(t *testing.T) {
	cases := []struct {
		name                              string
		taskCapMicros, monthlyLimitMicros int64
	}{
		{"task cap", 100, 20_000_000},
		{"monthly limit", 2_000_000, 1000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db, v := testkit.Open(t)
			testkit.SaveCredential(t, db, v, "openai", testServerHost, "sk-test-key")
			providerURL, headers := testkit.Provider(t, http.StatusOK, testkit.Fixture(t, "openai_basic.sse"))
			cfg := testkit.Config(providerURL)
			cfg.TaskCapMicros, cfg.MonthlyLimitMicros = c.taskCapMicros, c.monthlyLimitMicros
			engine := testkit.StartEngine(t, db, v, cfg)

			runID := submit(t, engine, "hi")
			events, state := waitTerminal(t, engine, runID)

			if state != run.BudgetExceeded {
				t.Fatalf("state = %q, want budget_exceeded", state)
			}
			if n := len(headers()); n != 0 {
				t.Errorf("the provider got %d requests, want 0", n)
			}
			if status := value[string](t, db, `SELECT status FROM tasks`); status != "budget_exceeded" {
				t.Errorf("task status = %q, want budget_exceeded", status)
			}
			if last := events[len(events)-1]; !strings.Contains(last.Payload, "the next call can cost") {
				t.Errorf("last event %s gives no budget reason", last.Payload)
			}
		})
	}
}

func TestAModelWithoutAPriceFailsTheRunBeforeTheCall(t *testing.T) {
	db, v := testkit.Open(t)
	testkit.SaveCredential(t, db, v, "openai", testServerHost, "sk-test-key")
	providerURL, headers := testkit.Provider(t, http.StatusOK, testkit.Fixture(t, "openai_basic.sse"))
	cfg := testkit.Config(providerURL)
	cfg.OpenAIModel = "fake-model"
	engine := testkit.StartEngine(t, db, v, cfg)

	runID := submit(t, engine, "hi")
	events, state := waitTerminal(t, engine, runID)

	if state != run.Failed {
		t.Fatalf("state = %q, want failed", state)
	}
	if reason := failureReason(t, events); !strings.Contains(reason, "fake-model") {
		t.Errorf("failure reason %q does not name the model", reason)
	}
	if n := len(headers()); n != 0 {
		t.Errorf("the provider got %d requests, want 0", n)
	}
}

// 22 input and 16 output tokens of qwen-plus at $0.40 and $1.20 per million tokens: 8.8 + 19.2 = 28 micro-USD.
func TestASettledCallAddsItsCostToTheTask(t *testing.T) {
	db, v := testkit.Open(t)
	testkit.SaveCredential(t, db, v, "openai", testServerHost, "sk-test-key")
	providerURL, _ := testkit.Provider(t, http.StatusOK, testkit.Fixture(t, "openai_usage.sse"))
	engine := testkit.StartEngine(t, db, v, testkit.Config(providerURL))

	runID := submit(t, engine, "hi")
	waitTerminal(t, engine, runID)

	if spent := value[int](t, db, `SELECT spent_usd_micros FROM tasks`); spent != 28 {
		t.Errorf("task spent %d micro-USD, want 28", spent)
	}
	if capMicros := value[int](t, db, `SELECT cap_usd_micros FROM tasks`); capMicros != 2_000_000 {
		t.Errorf("task cap %d micro-USD, want the default $2", capMicros)
	}
}

// 22 input and 16 output tokens at $0.50 and $2 per million tokens: 11 + 32 = 43 micro-USD.
func TestAnUnlistedModelIsBilledAtTheCustomRates(t *testing.T) {
	db, v := testkit.Open(t)
	testkit.SaveCredential(t, db, v, "openai", testServerHost, "sk-test-key")
	providerURL, _ := testkit.Provider(t, http.StatusOK, testkit.Fixture(t, "openai_usage.sse"))
	cfg := testkit.Config(providerURL)
	cfg.OpenAIModel = "fake-model"
	cfg.CustomPrice = &budget.Price{Input: 500_000, Output: 2_000_000}
	engine := testkit.StartEngine(t, db, v, cfg)

	runID := submit(t, engine, "hi")
	_, state := waitTerminal(t, engine, runID)

	if state != run.Succeeded {
		t.Fatalf("state = %q, want succeeded", state)
	}
	if spent := value[int](t, db, `SELECT spent_usd_micros FROM tasks`); spent != 43 {
		t.Errorf("task spent %d micro-USD, want 43", spent)
	}
}
