package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"

	"github.com/rickdaalhuizen/agentd/internal/config"
	"github.com/rickdaalhuizen/agentd/internal/fetch"
	"github.com/rickdaalhuizen/agentd/internal/gmail"
	"github.com/rickdaalhuizen/agentd/internal/jobs"
	"github.com/rickdaalhuizen/agentd/internal/oauth"
	"github.com/rickdaalhuizen/agentd/internal/outlook"
	"github.com/rickdaalhuizen/agentd/internal/run"
	"github.com/rickdaalhuizen/agentd/internal/store"
	"github.com/rickdaalhuizen/agentd/internal/tool"
	"github.com/rickdaalhuizen/agentd/internal/vault"
	"github.com/rickdaalhuizen/agentd/internal/web"
)

const (
	listenAddress = "127.0.0.1:8787"
	// A soft cap on the Go heap, the 60 MB run-peak target. Not measured on a device.
	heapLimitBytes = 64 << 20
	logLimitBytes  = 1 << 20
)

func main() {
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "serve":
		err = serve(false)
	case len(os.Args) == 3 && os.Args[1] == "serve" && os.Args[2] == "--no-auth":
		err = serve(true)
	case len(os.Args) == 3 && os.Args[1] == "backup":
		err = backup(os.Args[2])
	default:
		fmt.Fprintln(os.Stderr, "usage: agentd serve [--no-auth] | agentd backup <new file>")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func dataDirectory() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, "agentd"), err
}

func serve(noAuth bool) error {
	debug.SetMemoryLimit(heapLimitBytes)
	// The port is taken before the database opens: a second instance stops here and cannot fail the first one's running runs.
	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		return err
	}
	dataDir, err := dataDirectory()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	cfg, err := config.Load(filepath.Join(dataDir, "config.toml"))
	if err != nil {
		return err
	}
	logFile, err := openRotating(filepath.Join(dataDir, "agentd.log"), logLimitBytes)
	if err != nil {
		return err
	}
	log.SetOutput(logFile)
	db, err := store.Open(filepath.Join(dataDir, "agentd.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	v, err := vault.Load(filepath.Join(dataDir, "vault.key"))
	if err != nil {
		return err
	}

	ctx := context.Background()
	outbound := fetch.Client{}
	const telegramURL = "https://api.telegram.org"
	mail := outlook.New(db, v, oauth.Client{
		ClientID:  cfg.OutlookClientID,
		DeviceURL: "https://login.microsoftonline.com/common/oauth2/v2.0/devicecode",
		TokenURL:  "https://login.microsoftonline.com/common/oauth2/v2.0/token",
	}, outbound)
	gmailBox := gmail.New(db, v, cfg.GmailAddress)
	engine := run.New(db, v, cfg, tool.ClockNow, tool.WebFetch(outbound), tool.MemoryView(db), tool.MemorySearch(db),
		tool.MemoryEdit(db), tool.HTTPRequest(outbound, db, v), tool.ScheduleCreate(db, cfg.TaskCapMicros), tool.ScheduleList(db),
		tool.ScheduleCancel(db), tool.TodoAdd(db), tool.TodoList(db), tool.TodoDone(db),
		tool.TelegramSend(db, v, cfg.TelegramChatID, telegramURL), tool.MailSearch(mail), tool.MailRead(mail), tool.MailSend(mail), tool.CalendarList(mail),
		tool.GmailSearch(gmailBox), tool.GmailRead(gmailBox))
	if err := engine.Recover(ctx); err != nil {
		return err
	}
	handler, token, err := web.New(ctx, db, v, engine, mail, noAuth)
	if err != nil {
		return err
	}
	if token != "" {
		fmt.Printf("API token, shown only this once:\n%s\n", token)
	}
	go engine.Work(ctx)
	bridge := &jobs.Bridge{DB: db, Engine: engine, Vault: v, ChatID: cfg.TelegramChatID, BaseURL: telegramURL}
	engine.PageText = func(ctx context.Context, url string) (string, error) {
		resp, err := outbound.Get(ctx, url)
		if err != nil {
			return "", err
		}
		return fetch.Text(resp.Header.Get("Content-Type"), resp.Body), nil
	}
	engine.Notify = bridge.Say
	go bridge.Start(ctx)
	go jobs.Schedules(ctx, engine)
	fmt.Printf("agentd is serving on http://%s\n", listenAddress)
	return http.Serve(listener, handler)
}

// The copy holds no vault key: keep vault.key next to it, or saved credentials cannot be opened.
func backup(path string) error {
	dataDir, err := dataDirectory()
	if err != nil {
		return err
	}
	db, err := store.Open(filepath.Join(dataDir, "agentd.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Backup(context.Background(), path)
}
