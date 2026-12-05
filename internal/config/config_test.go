package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rickdaalhuizen/agentd/internal/budget"
	"github.com/rickdaalhuizen/agentd/internal/config"
)

func load(t *testing.T, text string) (config.Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return config.Load(path)
}

func TestEveryKeyIsRead(t *testing.T) {
	got, err := load(t, `
openai_base_url = "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"
openai_model = "qwen-plus"
custom_input_usd_per_m = 0.5
custom_output_usd_per_m = 2
task_cap_usd = 0.25
monthly_limit_usd = 7
telegram_chat_id = -1001234567890
outlook_client_id = "client"
gmail_address = "me@gmail.com"
`)
	if err != nil {
		t.Fatal(err)
	}
	if got.CustomPrice == nil || *got.CustomPrice != (budget.Price{Input: 500_000, Output: 2_000_000}) {
		t.Errorf("custom price = %+v, want 0.5 and 2 USD per million tokens", got.CustomPrice)
	}
	got.CustomPrice = nil
	want := config.Config{
		OpenAIBaseURL:      "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
		OpenAIModel:        "qwen-plus",
		TaskCapMicros:      250_000,
		MonthlyLimitMicros: 7_000_000,
		TelegramChatID:     -1001234567890,
		OutlookClientID:    "client",
		GmailAddress:       "me@gmail.com",
	}
	if got != want {
		t.Errorf("config = %+v, want %+v", got, want)
	}
}

func TestSpendingIsCappedWithoutAConfig(t *testing.T) {
	want := config.Config{TaskCapMicros: 2_000_000, MonthlyLimitMicros: 20_000_000}
	missing, err := config.Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil || missing != want {
		t.Errorf("missing file: config = %+v, error %v, want %+v", missing, err, want)
	}
	empty, err := load(t, "")
	if err != nil || empty != want {
		t.Errorf("empty file: config = %+v, error %v, want %+v", empty, err, want)
	}
}

func TestAnInvalidConfigIsRefusedByKey(t *testing.T) {
	for _, c := range []struct{ line, key string }{
		{`task_cap = 1`, "task_cap"},
		{"[limits]\ntask_cap_usd = 1", "limits"},
		{`openai_model = 3`, "openai_model"},
		{`task_cap_usd = "2"`, "task_cap_usd"},
		{`task_cap_usd = -1`, "task_cap_usd"},
		{`task_cap_usd = nan`, "task_cap_usd"},
		{`monthly_limit_usd = inf`, "monthly_limit_usd"},
		{`monthly_limit_usd = 1e30`, "monthly_limit_usd"},
		{"custom_input_usd_per_m = -1\ncustom_output_usd_per_m = 1", "custom_input_usd_per_m"},
		{`custom_input_usd_per_m = 1`, "custom_output_usd_per_m"},
		{`custom_output_usd_per_m = 1`, "custom_input_usd_per_m"},
		{`telegram_chat_id = 0`, "telegram_chat_id"},
		{`telegram_chat_id = "abc"`, "telegram_chat_id"},
		{`telegram_chat_id = 1.5`, "telegram_chat_id"},
		{`telegram_chat_id = 9223372036854775808`, "telegram_chat_id"},
	} {
		if _, err := load(t, c.line); err == nil || !strings.Contains(err.Error(), c.key) {
			t.Errorf("%q: error = %v, want one naming %s", c.line, err, c.key)
		}
	}
}
