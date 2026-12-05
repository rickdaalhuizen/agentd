package tool_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rickdaalhuizen/agentd/internal/fetch"
	"github.com/rickdaalhuizen/agentd/internal/oauth"
	"github.com/rickdaalhuizen/agentd/internal/outlook"
	"github.com/rickdaalhuizen/agentd/internal/testkit"
	"github.com/rickdaalhuizen/agentd/internal/tool"
)

func TestMailSearchRefusesATopOutsideOneToTwentyFive(t *testing.T) {
	db, v := testkit.Open(t)
	testkit.SaveCredential(t, db, v, "outlook_refresh", "login.microsoftonline.com", "R1")
	tl := tool.MailSearch(outlook.New(db, v, oauth.Client{ClientID: "test-client"}, fetch.Client{}))

	for _, args := range []string{`{"query":"invoice","top":-1}`, `{"query":"invoice","top":26}`} {
		out, err := tl.Run(context.Background(), []byte(args))
		if err != nil || !strings.HasPrefix(out, "refused:") {
			t.Errorf("args %s: out %q err %v, want a refusal", args, out, err)
		}
	}
}

func TestMailReadRefusesAnEmptyID(t *testing.T) {
	db, v := testkit.Open(t)
	tl := tool.MailRead(outlook.New(db, v, oauth.Client{}, fetch.Client{}))

	out, err := tl.Run(context.Background(), []byte(`{"id":""}`))
	if err != nil || !strings.HasPrefix(out, "refused:") {
		t.Fatalf("out %q err %v, want a refusal", out, err)
	}
}

func TestMailSearchWithoutSignInIsAToolError(t *testing.T) {
	db, v := testkit.Open(t)
	tl := tool.MailSearch(outlook.New(db, v, oauth.Client{ClientID: "test-client"}, fetch.Client{}))

	_, err := tl.Run(context.Background(), []byte(`{"query":"invoice"}`))
	if !errors.Is(err, outlook.ErrNotConnected) {
		t.Fatalf("err = %v, want ErrNotConnected", err)
	}
}

func TestMailSearchReturnsTheResultsAsMarkedData(t *testing.T) {
	db, v := testkit.Open(t)
	testkit.SaveCredential(t, db, v, "outlook_refresh", "login.microsoftonline.com", "R1")
	login := testkit.MicrosoftLogin(t, nil, nil, testkit.Reply{Status: http.StatusOK,
		Body: []byte(`{"access_token":"A2","refresh_token":"R2","expires_in":3600}`)})
	graph := testkit.MicrosoftGraph(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("$top"); got != "3" {
			t.Errorf("$top = %q, want the requested 3", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"value":[{"subject":"Invoice 7"}]}`))
	})
	tl := tool.MailSearch(outlook.New(db, v, login, graph))

	out, err := tl.Run(context.Background(), []byte(`{"query":"invoice","top":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "<external_data") || !strings.Contains(out, "Invoice 7") {
		t.Fatalf("out = %q, want the Graph result inside an external_data block", out)
	}
}

func TestMailToolsAreReadOnly(t *testing.T) {
	db, v := testkit.Open(t)
	svc := outlook.New(db, v, oauth.Client{}, fetch.Client{})
	for _, tl := range []tool.Tool{tool.MailSearch(svc), tool.MailRead(svc)} {
		if tl.Effect != tool.ReadOnly {
			t.Errorf("%s effect = %v, want ReadOnly", tl.Name, tl.Effect)
		}
	}
}

func TestHTTPRequestDoesNotLendTheOutlookRefreshToken(t *testing.T) {
	db, v := testkit.Open(t)
	testkit.SaveCredential(t, db, v, "outlook_refresh", "login.microsoftonline.com", "R1")
	tl := tool.HTTPRequest(fetch.Client{}, db, v)

	out, err := tl.Run(context.Background(), []byte(`{"method":"GET","url":"https://login.microsoftonline.com/","credential":"outlook_refresh"}`))
	if err != nil || !strings.HasPrefix(out, "refused:") {
		t.Fatalf("out %q err %v, want a refusal", out, err)
	}
}

func signedInService(t *testing.T, graph fetch.Client) *outlook.Service {
	t.Helper()
	db, v := testkit.Open(t)
	testkit.SaveCredential(t, db, v, "outlook_refresh", "login.microsoftonline.com", "R1")
	login := testkit.MicrosoftLogin(t, nil, nil, testkit.Reply{Status: http.StatusOK,
		Body: []byte(`{"access_token":"A2","refresh_token":"R2","expires_in":3600}`)})
	return outlook.New(db, v, login, graph)
}

func TestMailSendPostsTheDocumentedSendMailBody(t *testing.T) {
	graph := testkit.MicrosoftGraph(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1.0/me/sendMail" {
			t.Errorf("request = %s %s, want POST /v1.0/me/sendMail", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		want := `{"message":{"body":{"content":"See you at 9","contentType":"Text"},"subject":"Meeting",` +
			`"toRecipients":[{"emailAddress":{"address":"a@example.com"}}]},"saveToSentItems":true}`
		if string(body) != want {
			t.Errorf("body = %s, want %s", body, want)
		}
		w.WriteHeader(http.StatusAccepted)
	})
	tl := tool.MailSend(signedInService(t, graph))

	out, err := tl.Run(context.Background(), []byte(`{"to":["a@example.com"],"subject":"Meeting","body":"See you at 9"}`))
	if err != nil || out != "sent to 1 recipient(s)" {
		t.Fatalf("out %q err %v", out, err)
	}
}

func TestMailSendRefusesBadRecipientsWithoutCallingGraph(t *testing.T) {
	graph := testkit.MicrosoftGraph(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected Graph request %s", r.URL)
	})
	tl := tool.MailSend(signedInService(t, graph))

	for _, args := range []string{
		`{"to":[],"subject":"s","body":"b"}`,
		`{"to":["not an address"],"subject":"s","body":"b"}`,
		`{"to":["Bob <b@example.com>"],"subject":"s","body":"b"}`,
		`{"to":["a@example.com"],"subject":"","body":"b"}`,
		`{"to":["1@e.com","2@e.com","3@e.com","4@e.com","5@e.com","6@e.com","7@e.com","8@e.com","9@e.com","10@e.com","11@e.com"],"subject":"s","body":"b"}`,
	} {
		out, err := tl.Run(context.Background(), []byte(args))
		if err != nil || !strings.HasPrefix(out, "refused:") {
			t.Errorf("args %s: out %q err %v, want a refusal", args, out, err)
		}
	}
}

func TestMailSendNeedsApproval(t *testing.T) {
	db, v := testkit.Open(t)
	if tl := tool.MailSend(outlook.New(db, v, oauth.Client{}, fetch.Client{})); tl.Effect != tool.SideEffecting {
		t.Errorf("mail_send effect = %v, want SideEffecting", tl.Effect)
	}
}

func TestCalendarListAsksForTheRequestedWindow(t *testing.T) {
	graph := testkit.MicrosoftGraph(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.0/me/calendarView" {
			t.Errorf("path = %s, want /v1.0/me/calendarView", r.URL.Path)
		}
		q := r.URL.Query()
		start, err1 := time.Parse(time.RFC3339, q.Get("startDateTime"))
		end, err2 := time.Parse(time.RFC3339, q.Get("endDateTime"))
		if err1 != nil || err2 != nil {
			t.Fatalf("window %q..%q is not RFC 3339", q.Get("startDateTime"), q.Get("endDateTime"))
		}
		if d := end.Sub(start); d < 3*24*time.Hour-time.Hour || d > 3*24*time.Hour+time.Hour {
			t.Errorf("window = %v, want 3 days", d)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"value":[{"subject":"Standup"}]}`))
	})
	tl := tool.CalendarList(signedInService(t, graph))

	out, err := tl.Run(context.Background(), []byte(`{"days":3}`))
	if err != nil || !strings.HasPrefix(out, "<external_data") || !strings.Contains(out, "Standup") {
		t.Fatalf("out %q err %v", out, err)
	}
	if tl.Effect != tool.ReadOnly {
		t.Errorf("calendar_list effect = %v, want ReadOnly", tl.Effect)
	}
}

func TestCalendarListRefusesAWindowOutsideOneToThirtyOneDays(t *testing.T) {
	db, v := testkit.Open(t)
	tl := tool.CalendarList(outlook.New(db, v, oauth.Client{}, fetch.Client{}))
	for _, args := range []string{`{"days":-1}`, `{"days":32}`} {
		out, err := tl.Run(context.Background(), []byte(args))
		if err != nil || !strings.HasPrefix(out, "refused:") {
			t.Errorf("args %s: out %q err %v, want a refusal", args, out, err)
		}
	}
}
