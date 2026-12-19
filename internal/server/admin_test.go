package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golalink/internal/config"

	"github.com/gorilla/websocket"
)

func adminDo(srv *Server, method, path, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", key)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func withAdminKey(c *config.Config) { c.AdminKey = "admin-secret" }

func dialBot(t *testing.T, url, user string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	h := websocketHeaders()
	h.Set("User-Id", user)
	return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(url, "http")+"/v4/websocket", h)
}

// readUntilClose reads until the server closes the socket and returns the close
// code it sent.
func readUntilClose(t *testing.T, ws *websocket.Conn) int {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, _, err := ws.ReadMessage(); err != nil {
			var ce *websocket.CloseError
			if errors.As(err, &ce) {
				return ce.Code
			}
			t.Fatalf("socket ended without a close frame: %v", err)
		}
	}
}

func TestAdminRoutesAreHiddenWithoutAKey(t *testing.T) {
	srv := newTestServer(t, nil)
	if rec := adminDo(srv, http.MethodGet, "/v4/admin/bots", "secret", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 while no admin key is set", rec.Code)
	}
}

func TestAdminRoutesRejectTheNodePassword(t *testing.T) {
	srv := newTestServer(t, withAdminKey)
	for _, key := range []string{"", "secret", "admin-secretx"} {
		if rec := adminDo(srv, http.MethodGet, "/v4/admin/bots", key, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("key %q: status = %d, want 401", key, rec.Code)
		}
	}
	if rec := adminDo(srv, http.MethodGet, "/v4/admin/bots", "admin-secret", ""); rec.Code != http.StatusOK {
		t.Fatalf("admin key: status = %d, want 200", rec.Code)
	}
}

func TestAdminKeyMustDifferFromPassword(t *testing.T) {
	c := config.Default()
	c.Password = "same"
	c.AdminKey = "same"
	if c.Validate() == nil {
		t.Fatal("an admin key equal to the password was accepted")
	}
}

func TestAdminDisconnectClosesOnlyThatBot(t *testing.T) {
	srv := newTestServer(t, withAdminKey)
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()
	target, _, err := dialBot(t, httpSrv.URL, "111")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	other, _, err := dialBot(t, httpSrv.URL, "222")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	for _, ws := range []*websocket.Conn{target, other} {
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := ws.ReadMessage(); err != nil {
			t.Fatalf("ready: %v", err)
		}
	}

	rec := adminDo(srv, http.MethodGet, "/v4/admin/bots", "admin-secret", "")
	var bots []struct {
		UserID   string `json:"userId"`
		Sessions []any  `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &bots); err != nil || len(bots) != 2 || bots[0].UserID != "111" {
		t.Fatalf("bots = %s, err = %v", rec.Body.String(), err)
	}

	rec = adminDo(srv, http.MethodPost, "/v4/admin/bots/111/disconnect", "admin-secret", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"disconnectedSessions":1`) {
		t.Fatalf("disconnect = %d %s", rec.Code, rec.Body.String())
	}
	if code := readUntilClose(t, target); code != closeAdminDisconnect {
		t.Fatalf("close code = %d, want %d", code, closeAdminDisconnect)
	}
	srv.mu.Lock()
	remaining := len(srv.sessions)
	srv.mu.Unlock()
	if remaining != 1 {
		t.Fatalf("%d sessions left, want only the other bot's", remaining)
	}
	// A disconnect is not a suspension: the bot may come straight back.
	again, _, err := dialBot(t, httpSrv.URL, "111")
	if err != nil {
		t.Fatalf("reconnect after disconnect: %v", err)
	}
	again.Close()
}

func TestAdminSuspendBlocksTheBotUntilLifted(t *testing.T) {
	srv := newTestServer(t, withAdminKey)
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()
	ws, _, err := dialBot(t, httpSrv.URL, "111")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	rec := adminDo(srv, http.MethodPut, "/v4/admin/suspensions/111", "admin-secret", `{"reason":"濫用","durationSeconds":600}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"disconnectedSessions":1`) {
		t.Fatalf("suspend = %d %s", rec.Code, rec.Body.String())
	}
	if code := readUntilClose(t, ws); code != closeAdminSuspended {
		t.Fatalf("close code = %d, want %d", code, closeAdminSuspended)
	}
	if _, resp, err := dialBot(t, httpSrv.URL, "111"); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("suspended bot reconnected: err = %v", err)
	}
	if rec := adminDo(srv, http.MethodGet, "/v4/admin/suspensions", "admin-secret", ""); !strings.Contains(rec.Body.String(), `"userId":"111"`) {
		t.Fatalf("suspensions = %s", rec.Body.String())
	}

	if rec := adminDo(srv, http.MethodDelete, "/v4/admin/suspensions/111", "admin-secret", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("lift = %d", rec.Code)
	}
	if rec := adminDo(srv, http.MethodDelete, "/v4/admin/suspensions/111", "admin-secret", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second lift = %d, want 404", rec.Code)
	}
	back, _, err := dialBot(t, httpSrv.URL, "111")
	if err != nil {
		t.Fatalf("reconnect after lift: %v", err)
	}
	back.Close()
}

func TestAdminSuspensionExpires(t *testing.T) {
	srv := newTestServer(t, withAdminKey)
	srv.suspensions["111"] = suspension{created: time.Now().Add(-time.Minute), until: time.Now().Add(-time.Second)}
	if _, barred := srv.suspended("111"); barred {
		t.Fatal("an expired suspension still applies")
	}
}

func TestAdminSuspendRejectsBadInput(t *testing.T) {
	srv := newTestServer(t, withAdminKey)
	for path, body := range map[string]string{
		"/v4/admin/suspensions/abc": "",
		"/v4/admin/suspensions/111": `{"durationSeconds":-1}`,
	} {
		if rec := adminDo(srv, http.MethodPut, path, "admin-secret", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s %s: status = %d, want 400", path, body, rec.Code)
		}
	}
	if rec := adminDo(srv, http.MethodPut, "/v4/admin/suspensions/111", "admin-secret", `{"unknown":1}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown field: status = %d, want 400", rec.Code)
	}
}
