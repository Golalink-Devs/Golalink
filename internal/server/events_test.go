package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golalink/internal/config"
	"golalink/internal/protocol"
	"golalink/internal/webhook"

	"github.com/gorilla/websocket"
)

// webhookNode is a node whose webhook posts to a recorder, so a test can see
// the node events it sends. The periodic player report is filtered out.
type webhookNode struct {
	srv    *Server
	http   *httptest.Server
	events chan protocol.Object
}

func newWebhookNode(t *testing.T) *webhookNode {
	t.Helper()
	events := make(chan protocol.Object, 64)
	recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e protocol.Object
		body, _ := io.ReadAll(r.Body)
		if json.Unmarshal(body, &e) == nil && e["type"] != webhook.PlayerStateType {
			events <- e
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(recorder.Close)
	c := config.Default()
	c.Password = "secret"
	c.AdminKey = "admin-secret"
	c.InProcessAudio = false
	c.YTDLPEnabled = false
	c.Webhook = config.Webhook{Enable: true, URL: recorder.URL}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := New(c, Dependencies{
		Loader: stubLoader{}, Engine: stubEngine{}, Voice: stubVoice{}, Logger: logger,
		Webhook: webhook.New(c.Webhook, logger),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	node := &webhookNode{srv: srv, http: httptest.NewServer(srv.Handler()), events: events}
	t.Cleanup(node.http.Close)
	return node
}

// next returns the next node event, which must be of the given type.
func (n *webhookNode) next(t *testing.T, kind string) protocol.Object {
	t.Helper()
	select {
	case e := <-n.events:
		if e["type"] != kind {
			t.Fatalf("event %v, want %s", e, kind)
		}
		if _, ok := e["sessionId"]; ok {
			t.Fatalf("event %s carries the session id", kind)
		}
		return e
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s was posted", kind)
		return nil
	}
}

// open connects a bot and returns its socket and session id.
func (n *webhookNode) open(t *testing.T, user, sessionID string) (*websocket.Conn, string) {
	t.Helper()
	h := websocketHeaders()
	h.Set("User-Id", user)
	if sessionID != "" {
		h.Set("Session-Id", sessionID)
	}
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(n.http.URL, "http")+"/v4/websocket", h)
	if err != nil {
		t.Fatal(err)
	}
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	var ready struct {
		SessionID string `json:"sessionId"`
	}
	if err := ws.ReadJSON(&ready); err != nil {
		t.Fatal(err)
	}
	return ws, ready.SessionID
}

func (n *webhookNode) request(t *testing.T, method, path, key, body string) int {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", key)
	rec := httptest.NewRecorder()
	n.srv.Handler().ServeHTTP(rec, req)
	return rec.Code
}

func TestSessionLifecycleIsPostedToTheWebhook(t *testing.T) {
	n := newWebhookNode(t)
	ws, id := n.open(t, "111", "")
	if e := n.next(t, webhook.SessionConnectType); e["userId"] != "111" || e["client"] != "test/1" {
		t.Fatalf("connect = %v", e)
	}
	if code := n.request(t, http.MethodPatch, "/v4/sessions/"+id, "secret", `{"resuming":true,"timeout":1}`); code != http.StatusOK {
		t.Fatalf("enable resuming = %d", code)
	}

	ws.Close()
	if e := n.next(t, webhook.SessionDisconnectType); e["resumable"] != true || e["timeoutSeconds"] != 1.0 {
		t.Fatalf("disconnect = %v", e)
	}
	ws, _ = n.open(t, "111", id)
	if e := n.next(t, webhook.SessionResumeType); e["userId"] != "111" {
		t.Fatalf("resume = %v", e)
	} else if _, ok := e["downtimeMs"].(float64); !ok {
		t.Fatalf("resume has no downtime: %v", e)
	}

	// Leaving again and staying away past the timeout ends the session.
	ws.Close()
	n.next(t, webhook.SessionDisconnectType)
	if e := n.next(t, webhook.SessionCloseType); e["reason"] != "resume timeout expired" {
		t.Fatalf("close = %v", e)
	}

	// A bot that never asked to resume is gone with its socket, in one event.
	ws, _ = n.open(t, "222", "")
	n.next(t, webhook.SessionConnectType)
	ws.Close()
	if e := n.next(t, webhook.SessionDisconnectType); e["resumable"] != false {
		t.Fatalf("disconnect = %v", e)
	}
}

func TestAdminActionsArePostedToTheWebhook(t *testing.T) {
	n := newWebhookNode(t)
	ws, _ := n.open(t, "111", "")
	defer ws.Close()
	n.next(t, webhook.SessionConnectType)

	if code := n.request(t, http.MethodPost, "/v4/admin/bots/111/disconnect", "admin-secret", ""); code != http.StatusOK {
		t.Fatalf("disconnect = %d", code)
	}
	if e := n.next(t, webhook.AdminDisconnectType); e["userId"] != "111" || e["disconnectedSessions"] != 1.0 {
		t.Fatalf("admin disconnect = %v", e)
	}

	ws2, _ := n.open(t, "111", "")
	defer ws2.Close()
	n.next(t, webhook.SessionConnectType)
	if code := n.request(t, http.MethodPut, "/v4/admin/suspensions/111", "admin-secret", `{"reason":"abuse"}`); code != http.StatusOK {
		t.Fatalf("suspend = %d", code)
	}
	if e := n.next(t, webhook.AdminSuspendType); e["reason"] != "abuse" || e["until"] != nil || e["disconnectedSessions"] != 1.0 {
		t.Fatalf("suspend = %v", e)
	}
	if code := n.request(t, http.MethodDelete, "/v4/admin/suspensions/111", "admin-secret", ""); code != http.StatusNoContent {
		t.Fatalf("lift = %d", code)
	}
	if e := n.next(t, webhook.AdminUnsuspendType); e["userId"] != "111" {
		t.Fatalf("lift = %v", e)
	}
	// Sessions the admin closed are reported by the admin event alone.
	select {
	case e := <-n.events:
		t.Fatalf("unexpected extra event %v", e)
	case <-time.After(200 * time.Millisecond):
	}
}
