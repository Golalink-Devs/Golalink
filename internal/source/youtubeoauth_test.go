package source

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golalink/internal/config"
)

func TestYouTubeOAuthDeviceAndRefresh(t *testing.T) {
	var polls, refreshes int
	mux := http.NewServeMux()
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["client_id"] != youtubeVRClientID || b["device_model"] != "PICO4" || b["device_id"] == "" {
			t.Error("invalid device request")
		}
		_, _ = io.WriteString(w, `{"device_code":"private-device","user_code":"CODE","verification_url":"https://www.google.com/device","interval":1,"expires_in":20}`)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["client_id"] != youtubeVRClientID || b["client_secret"] != youtubeVRClientSecret {
			t.Error("incorrect client")
		}
		if b["grant_type"] == "refresh_token" {
			refreshes++
			if b["refresh_token"] != "refresh-secret" {
				t.Error("incorrect refresh token")
			}
			_, _ = io.WriteString(w, `{"access_token":"refreshed","expires_in":3600}`)
			return
		}
		polls++
		if b["code"] != "private-device" {
			t.Error("incorrect device code")
		}
		if polls == 1 {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"authorization_pending"}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"access-secret","refresh_token":"refresh-secret","expires_in":3600}`)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	path := filepath.Join(t.TempDir(), "token.json")
	o := newYouTubeOAuth(ts.Client(), "", path)
	o.deviceURL = ts.URL + "/device"
	o.tokenURL = ts.URL + "/token"
	shown := false
	err := o.login(t.Context(), func(link, code string) { shown = link == "https://www.google.com/device" && code == "CODE" })
	if err != nil {
		t.Fatal(err)
	}
	if !shown || polls != 2 {
		t.Fatalf("shown=%v polls=%d", shown, polls)
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), "refresh-secret") {
		t.Fatal("missing persisted refresh token")
	}
	restored := newYouTubeOAuth(ts.Client(), "", path)
	restored.tokenURL = ts.URL + "/token"
	if err = restored.load(); err != nil {
		t.Fatal(err)
	}
	tok, err := restored.token(t.Context())
	if err != nil || tok != "refreshed" {
		t.Fatalf("refresh failed: %v", err)
	}
	_, err = restored.token(t.Context())
	if err != nil || refreshes != 1 {
		t.Fatalf("cached refreshes=%d err=%v", refreshes, err)
	}
}

func TestYouTubeOAuthRestrictedToVRAndYouTube(t *testing.T) {
	c := config.Default()
	c.YoutubeOAuthEnabled = true
	c.YoutubeOAuthRefreshToken = "refresh-secret"
	s := New(c)
	defer s.Close()
	s.ytOAuth.access = "access-secret"
	s.ytOAuth.expires = time.Now().Add(time.Hour)
	s.HTTP.Transport = bilibiliTestTransport(func(r *http.Request) (*http.Response, error) {
		want := ""
		if strings.Contains(r.Header.Get("User-Agent"), "youtube.vr") {
			want = "Bearer access-secret"
		}
		if got := r.Header.Get("Authorization"); got != want {
			t.Errorf("authorization=%q want %q", got, want)
		}
		w := httptest.NewRecorder()
		_, _ = io.WriteString(w, `{}`)
		res := w.Result()
		res.Request = r
		return res, nil
	})
	for _, c := range s.itClients() {
		_, err := s.itCall(context.Background(), c, c.Version, "player", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.itCallHost(context.Background(), "https://evil.example", s.itClients()[0], "v", "player", map[string]any{})
	if err == nil {
		t.Fatal("sent credentials to untrusted host")
	}
}
