package outlook

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rickdaalhuizen/agentd/internal/fetch"
	"github.com/rickdaalhuizen/agentd/internal/oauth"
	"github.com/rickdaalhuizen/agentd/internal/store"
	"github.com/rickdaalhuizen/agentd/internal/vault"
)

var (
	ErrPending      = errors.New("outlook: a sign-in is already pending")
	ErrNoClientID   = errors.New("outlook: set outlook_client_id in config.toml first")
	ErrNotConnected = errors.New("outlook: not connected, sign in with POST /api/outlook/connect first")
)

const (
	credentialName = "outlook_refresh"
	loginHost      = "login.microsoftonline.com"
	graphHost      = "graph.microsoft.com"
	graphMessages  = "https://graph.microsoft.com/v1.0/me/messages"
	graphSendMail  = "https://graph.microsoft.com/v1.0/me/sendMail"
	graphCalendar  = "https://graph.microsoft.com/v1.0/me/calendarView"
	scope          = "offline_access Mail.Read Mail.Send Calendars.Read"
	eventFields    = "subject,start,end,location,organizer,isAllDay"
	summaryFields  = "id,subject,from,receivedDateTime,bodyPreview"
	bodyFields     = "id,subject,from,receivedDateTime,body"
)

// Service holds the sign-in state. The refresh token lives in the vault, the access token only in memory.
type Service struct {
	db    *store.DB
	v     *vault.Vault
	login oauth.Client
	graph fetch.Client

	mu              sync.Mutex
	pending         bool
	userCode        string
	verificationURI string
	lastErr         string
	access          string
	expires         time.Time
}

func New(db *store.DB, v *vault.Vault, login oauth.Client, graph fetch.Client) *Service {
	return &Service{db: db, v: v, login: login, graph: graph}
}

type Status struct {
	Connected       bool   `json:"connected"`
	Pending         bool   `json:"pending"`
	UserCode        string `json:"user_code,omitempty"`
	VerificationURI string `json:"verification_uri,omitempty"`
	Error           string `json:"error,omitempty"`
}

// Start begins a device-code sign-in and returns the code the owner enters. The sign-in completes in the background.
func (s *Service) Start(ctx context.Context) (Status, error) {
	if s.login.ClientID == "" {
		return Status{}, ErrNoClientID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending {
		return Status{}, ErrPending
	}
	dc, err := s.login.RequestDeviceCode(ctx, scope)
	if err != nil {
		return Status{}, err
	}
	s.pending, s.userCode, s.verificationURI, s.lastErr = true, dc.UserCode, dc.VerificationURI, ""
	go s.finishSignIn(dc)
	return Status{Pending: true, UserCode: dc.UserCode, VerificationURI: dc.VerificationURI}, nil
}

func (s *Service) finishSignIn(dc oauth.DeviceCode) {
	tok, err := s.login.WaitForDevice(context.Background(), dc)
	if err == nil {
		err = s.saveRefresh(context.Background(), tok.RefreshToken)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending, s.userCode, s.verificationURI = false, "", ""
	if err != nil {
		s.lastErr = err.Error()
		return
	}
	s.access, s.expires = tok.AccessToken, time.Now().Add(tok.ExpiresIn)
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var connected bool
	err := s.db.Read.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM credentials WHERE name = ?)`, credentialName).Scan(&connected)
	if err != nil {
		return Status{}, err
	}
	return Status{Connected: connected, Pending: s.pending, UserCode: s.userCode,
		VerificationURI: s.verificationURI, Error: s.lastErr}, nil
}

func (s *Service) saveRefresh(ctx context.Context, refresh string) error {
	if refresh == "" {
		return errors.New("outlook: the sign-in returned no refresh token")
	}
	return s.v.SaveCredential(ctx, s.db, credentialName, loginHost, refresh)
}

// accessToken returns the cached access token, or exchanges the stored refresh token for a new one and stores the rotated refresh token.
func (s *Service) accessToken(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access != "" && time.Now().Before(s.expires) {
		return s.access, nil
	}
	if s.login.ClientID == "" {
		return "", ErrNoClientID
	}
	refresh, _, err := s.v.Credential(ctx, s.db, credentialName)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotConnected
	}
	if err != nil {
		return "", err
	}
	tok, err := s.login.Refresh(ctx, refresh)
	if err != nil {
		return "", err
	}
	if err := s.saveRefresh(ctx, tok.RefreshToken); err != nil {
		return "", err
	}
	s.access, s.expires = tok.AccessToken, time.Now().Add(tok.ExpiresIn)
	return s.access, nil
}

func (s *Service) Search(ctx context.Context, query string, top int) (fetch.Response, error) {
	q := url.Values{}
	q.Set("$search", `"`+strings.ReplaceAll(query, `"`, "")+`"`)
	q.Set("$top", strconv.Itoa(top))
	q.Set("$select", summaryFields)
	return s.send(ctx, fetch.Request{Method: http.MethodGet, URL: graphMessages + "?" + q.Encode()})
}

func (s *Service) Read(ctx context.Context, id string) (fetch.Response, error) {
	q := url.Values{}
	q.Set("$select", bodyFields)
	return s.send(ctx, fetch.Request{Method: http.MethodGet, URL: graphMessages + "/" + url.PathEscape(id) + "?" + q.Encode()})
}

// Send mails a plain-text message from the owner's account and keeps a copy in Sent Items.
func (s *Service) Send(ctx context.Context, to []string, subject, body string) (fetch.Response, error) {
	type address struct {
		EmailAddress struct {
			Address string `json:"address"`
		} `json:"emailAddress"`
	}
	var recipients []address
	for _, a := range to {
		var r address
		r.EmailAddress.Address = a
		recipients = append(recipients, r)
	}
	payload, err := json.Marshal(map[string]any{
		"message": map[string]any{
			"subject":      subject,
			"body":         map[string]string{"contentType": "Text", "content": body},
			"toRecipients": recipients,
		},
		"saveToSentItems": true,
	})
	if err != nil {
		return fetch.Response{}, err
	}
	return s.send(ctx, fetch.Request{Method: http.MethodPost, URL: graphSendMail, Body: payload,
		Header: http.Header{"Content-Type": {"application/json"}}})
}

func (s *Service) Events(ctx context.Context, from, to time.Time, top int) (fetch.Response, error) {
	q := url.Values{}
	q.Set("startDateTime", from.UTC().Format(time.RFC3339))
	q.Set("endDateTime", to.UTC().Format(time.RFC3339))
	q.Set("$top", strconv.Itoa(top))
	q.Set("$select", eventFields)
	q.Set("$orderby", "start/dateTime")
	return s.send(ctx, fetch.Request{Method: http.MethodGet, URL: graphCalendar + "?" + q.Encode()})
}

// send adds the access token and removes it from the reply.
func (s *Service) send(ctx context.Context, req fetch.Request) (fetch.Response, error) {
	token, err := s.accessToken(ctx)
	if err != nil {
		return fetch.Response{}, err
	}
	resp, err := s.graph.DoBearer(ctx, req, graphHost, token)
	resp.Body = bytes.ReplaceAll(resp.Body, []byte(token), []byte("[redacted]"))
	return resp, err
}
