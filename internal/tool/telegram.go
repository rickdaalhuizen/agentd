package tool

import (
	"context"
	"encoding/json"

	"github.com/rickdaalhuizen/agentd/internal/store"
	"github.com/rickdaalhuizen/agentd/internal/telegram"
	"github.com/rickdaalhuizen/agentd/internal/vault"
)

func TelegramSend(db *store.DB, v *vault.Vault, chatID int64, baseURL string) Tool {
	return Tool{
		Name:        "telegram_send",
		Description: "Sends a text message to the owner's Telegram chat. It cannot message anyone else.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
		Effect:      SideEffecting,
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct{ Text string }
			if err := json.Unmarshal(args, &in); err != nil || in.Text == "" {
				return refused("the arguments do not match the schema")
			}
			bot, ok, err := telegram.Load(ctx, db, v, chatID, baseURL)
			if err != nil {
				return "", err
			}
			if !ok {
				return refused("Telegram is not set up: save the bot token with PUT /api/credentials/telegram and set telegram_chat_id in config.toml")
			}
			if err := bot.Send(ctx, in.Text); err != nil {
				return "", err
			}
			return "sent", nil
		},
	}
}
