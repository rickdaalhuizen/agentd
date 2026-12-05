package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"

	"github.com/BurntSushi/toml"

	"github.com/rickdaalhuizen/agentd/internal/budget"
)

// Config holds no secret: those live in the vault. A zero TelegramChatID, a nil CustomPrice and an empty string mean "not set".
type Config struct {
	OpenAIBaseURL      string
	OpenAIModel        string
	CustomPrice        *budget.Price
	TaskCapMicros      int64
	MonthlyLimitMicros int64
	TelegramChatID     int64
	OutlookClientID    string
	GmailAddress       string
}

// Load reads the TOML file at path. A missing file leaves every key at its default; an unknown key or an invalid value is an error.
func Load(path string) (Config, error) {
	c, err := load(path)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func load(path string) (Config, error) {
	file := struct {
		OpenAIBaseURL       string   `toml:"openai_base_url"`
		OpenAIModel         string   `toml:"openai_model"`
		CustomInputUSDPerM  *float64 `toml:"custom_input_usd_per_m"`
		CustomOutputUSDPerM *float64 `toml:"custom_output_usd_per_m"`
		TaskCapUSD          float64  `toml:"task_cap_usd"`
		MonthlyLimitUSD     float64  `toml:"monthly_limit_usd"`
		TelegramChatID      *int64   `toml:"telegram_chat_id"`
		OutlookClientID     string   `toml:"outlook_client_id"`
		GmailAddress        string   `toml:"gmail_address"`
	}{TaskCapUSD: 2, MonthlyLimitUSD: 20}
	meta, err := toml.DecodeFile(path, &file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Config{}, err
	}
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return Config{}, fmt.Errorf("unknown key %s", unknown[0])
	}

	c := Config{
		OpenAIBaseURL:   file.OpenAIBaseURL,
		OpenAIModel:     file.OpenAIModel,
		OutlookClientID: file.OutlookClientID,
		GmailAddress:    file.GmailAddress,
	}
	if c.TaskCapMicros, err = micros("task_cap_usd", file.TaskCapUSD); err != nil {
		return Config{}, err
	}
	if c.MonthlyLimitMicros, err = micros("monthly_limit_usd", file.MonthlyLimitUSD); err != nil {
		return Config{}, err
	}
	if (file.CustomInputUSDPerM == nil) != (file.CustomOutputUSDPerM == nil) {
		return Config{}, errors.New("set both custom_input_usd_per_m and custom_output_usd_per_m, or neither")
	}
	if file.CustomInputUSDPerM != nil {
		c.CustomPrice = &budget.Price{}
		if c.CustomPrice.Input, err = micros("custom_input_usd_per_m", *file.CustomInputUSDPerM); err != nil {
			return Config{}, err
		}
		if c.CustomPrice.Output, err = micros("custom_output_usd_per_m", *file.CustomOutputUSDPerM); err != nil {
			return Config{}, err
		}
	}
	if file.TelegramChatID != nil {
		if *file.TelegramChatID == 0 {
			return Config{}, errors.New("telegram_chat_id is a non-zero whole number")
		}
		c.TelegramChatID = *file.TelegramChatID
	}
	return c, nil
}

func micros(key string, usd float64) (int64, error) {
	if !(usd >= 0 && usd*1_000_000 < math.MaxInt64) {
		return 0, fmt.Errorf("%s = %v is not an amount in USD", key, usd)
	}
	return int64(math.Round(usd * 1_000_000)), nil
}
