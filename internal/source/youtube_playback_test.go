package source

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golalink/internal/config"
	"golalink/internal/protocol"
)

func TestYouTubePlaybackTriesAnotherClientAfterRejectedURL(t *testing.T) {
	c := config.Default()
	c.YTDLPEnabled = false
	c.YoutubeAutoPoToken = false
	s := New(c)
	t.Cleanup(s.Close)
	var clients []string
	s.HTTP.Transport = bilibiliTestTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if r.URL.Path == "/youtubei/v1/player" {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			name := "ANDROID_VR"
			if strings.Contains(string(b), `"clientName":"ANDROID"`) {
				name = "ANDROID"
			}
			clients = append(clients, name)
			_, _ = io.WriteString(w, `{"playabilityStatus":{"status":"OK"},"streamingData":{"formats":[{"url":"https://media.example/`+name+`","mimeType":"audio/mp4"}]}}`)
		} else if r.URL.Path == "/ANDROID" {
			w.WriteHeader(http.StatusForbidden)
		} else {
			_, _ = io.WriteString(w, "audio")
		}
		res := w.Result()
		res.Request = r
		return res, nil
	})
	track := &protocol.Track{Info: protocol.TrackInfo{Identifier: "dQw4w9WgXcQ", SourceName: "youtube"}}
	body, err := s.Open(t.Context(), track)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	got, err := io.ReadAll(body)
	if err != nil || string(got) != "audio" {
		t.Fatalf("body = %q, %v", got, err)
	}
	if strings.Join(clients, ",") != "ANDROID,ANDROID_VR" {
		t.Fatalf("client order = %v", clients)
	}
}

func TestYouTubePlaybackReportsNativeFailureWhenFallbackDisabled(t *testing.T) {
	c := config.Default()
	c.YTDLPEnabled = false
	c.YoutubeAutoPoToken = false
	s := New(c)
	t.Cleanup(s.Close)
	s.HTTP.Transport = bilibiliTestTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		_, _ = io.WriteString(w, `{"playabilityStatus":{"status":"LOGIN_REQUIRED","reason":"Sign in required"}}`)
		res := w.Result()
		res.Request = r
		return res, nil
	})
	track := &protocol.Track{Info: protocol.TrackInfo{Identifier: "dQw4w9WgXcQ", SourceName: "youtube"}}
	_, err := s.Open(t.Context(), track)
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"ANDROID", "ANDROID_VR", "IOS", "LOGIN_REQUIRED", "yt-dlp is disabled"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestYouTubePlaybackFallback(t *testing.T) {
	for _, tc := range []struct {
		name        string
		nativeErr   error
		status      int
		fallbackErr error
		wantError   []string
	}{
		{name: "native resolution fails", nativeErr: errors.New("native unavailable")},
		{name: "native media rejected", status: http.StatusForbidden},
		{name: "both paths fail", nativeErr: errors.New("native unavailable"), fallbackErr: errors.New("yt-dlp unavailable"), wantError: []string{"native unavailable", "yt-dlp unavailable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(config.Default())
			t.Cleanup(s.Close)
			s.HTTP.Transport = bilibiliTestTransport(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				if r.URL.Path == "/native" {
					w.WriteHeader(tc.status)
				} else {
					_, _ = io.WriteString(w, "audio")
				}
				res := w.Result()
				res.Request = r
				return res, nil
			})
			native := func(context.Context) (string, map[string]string, error) {
				return "https://media.example/native", nil, tc.nativeErr
			}
			fallbackCalls := 0
			fallback := func(context.Context) (string, map[string]string, error) {
				fallbackCalls++
				return "https://media.example/fallback", nil, tc.fallbackErr
			}
			body, err := s.openTrackMediaWithFallback(t.Context(), native, fallback)
			if fallbackCalls != 1 {
				t.Fatalf("fallback called %d times, want 1", fallbackCalls)
			}
			if len(tc.wantError) > 0 {
				if err == nil {
					t.Fatal("expected both errors")
				}
				for _, want := range tc.wantError {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not contain %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer body.Close()
			got, err := io.ReadAll(body)
			if err != nil || string(got) != "audio" {
				t.Fatalf("fallback body = %q, %v", got, err)
			}
		})
	}
}
