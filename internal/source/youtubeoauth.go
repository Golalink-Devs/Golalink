package source

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// These Android VR OAuth client details and device flow match Lavalink's
// youtube-source. TV tokens are issued to a different client and cannot be used.
const youtubeVRClientID = "652469312169-4lvs9bnhr9lpns9v451j5oivd81vjvu1.apps.googleusercontent.com"
const youtubeVRClientSecret = "3fTWrBJI5Uojm1TK7_iJCW5Z"
const youtubeOAuthDeviceURL = "https://www.youtube.com/o/oauth2/device/code"
const youtubeOAuthTokenURL = "https://www.youtube.com/o/oauth2/token"

type youtubeOAuth struct {
	mu                  sync.Mutex
	http                *http.Client
	refresh, access     string
	expires             time.Time
	path                string
	tokenURL, deviceURL string
}
type youtubeOAuthResponse struct {
	AccessToken     string `json:"access_token"`
	RefreshToken    string `json:"refresh_token"`
	ExpiresIn       int    `json:"expires_in"`
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_url"`
	Interval        int    `json:"interval"`
	Error           string `json:"error"`
}

func newYouTubeOAuth(client *http.Client, token, path string) *youtubeOAuth {
	h := *client
	// Redirects can replay the body containing a refresh token.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &youtubeOAuth{http: &h, refresh: token, path: path, tokenURL: youtubeOAuthTokenURL, deviceURL: youtubeOAuthDeviceURL}
}
func (o *youtubeOAuth) post(ctx context.Context, target string, payload map[string]string) (youtubeOAuthResponse, error) {
	var result youtubeOAuthResponse
	b, err := json.Marshal(payload)
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(b))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.http.Do(req)
	if err != nil {
		return result, errors.New("YouTube OAuth request failed")
	}
	defer resp.Body.Close()
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result)
	if err != nil {
		return youtubeOAuthResponse{}, fmt.Errorf("YouTube OAuth returned invalid response (HTTP %d)", resp.StatusCode)
	}
	if result.Error != "" {
		switch result.Error {
		case "authorization_pending", "slow_down", "expired_token", "access_denied", "invalid_grant", "invalid_client":
			return result, errors.New("YouTube OAuth: " + result.Error)
		default:
			return result, errors.New("YouTube OAuth request rejected")
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return result, fmt.Errorf("YouTube OAuth returned HTTP %d", resp.StatusCode)
	}
	return result, nil
}
func (o *youtubeOAuth) load() error {
	if o.refresh != "" {
		return nil
	}
	b, err := os.ReadFile(o.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read YouTube OAuth token file: %w", err)
	}
	var v struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err = json.Unmarshal(b, &v); err != nil || v.RefreshToken == "" {
		return errors.New("invalid YouTube OAuth token file")
	}
	o.refresh = v.RefreshToken
	return nil
}
func (o *youtubeOAuth) token(ctx context.Context) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.access != "" && time.Now().Before(o.expires) {
		return o.access, nil
	}
	if o.refresh == "" {
		return "", errors.New("YouTube Android VR login not complete")
	}
	res, err := o.post(ctx, o.tokenURL, map[string]string{"client_id": youtubeVRClientID, "client_secret": youtubeVRClientSecret, "refresh_token": o.refresh, "grant_type": "refresh_token"})
	if err != nil {
		return "", err
	}
	if res.AccessToken == "" || res.ExpiresIn <= 0 {
		return "", errors.New("invalid YouTube OAuth token response")
	}
	o.access = res.AccessToken
	o.expires = time.Now().Add(time.Duration(res.ExpiresIn)*time.Second - 30*time.Second)
	return o.access, nil
}
func (o *youtubeOAuth) login(ctx context.Context, show func(string, string)) error {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	res, err := o.post(ctx, o.deviceURL, map[string]string{"client_id": youtubeVRClientID, "scope": "https://www.googleapis.com/auth/youtube", "device_id": hex.EncodeToString(random[:]), "device_model": "PICO4"})
	if err != nil {
		return err
	}
	u, err := url.Parse(res.VerificationURL)
	if err != nil || u.Scheme != "https" || (u.Hostname() != "google.com" && !strings.HasSuffix(u.Hostname(), ".google.com") && u.Hostname() != "youtube.com" && !strings.HasSuffix(u.Hostname(), ".youtube.com")) || res.DeviceCode == "" || res.UserCode == "" || res.ExpiresIn <= 0 {
		return errors.New("invalid YouTube OAuth device response")
	}
	show(res.VerificationURL, res.UserCode)
	interval := time.Duration(res.Interval) * time.Second
	if interval < time.Second {
		interval = 5 * time.Second
	}
	deadline, cancel := context.WithTimeout(ctx, time.Duration(res.ExpiresIn)*time.Second)
	defer cancel()
	for {
		timer := time.NewTimer(interval)
		select {
		case <-deadline.Done():
			timer.Stop()
			return deadline.Err()
		case <-timer.C:
		}
		token, err := o.post(deadline, o.tokenURL, map[string]string{"client_id": youtubeVRClientID, "client_secret": youtubeVRClientSecret, "code": res.DeviceCode, "grant_type": "http://oauth.net/grant_type/device/1.0"})
		if err != nil {
			if token.Error == "authorization_pending" {
				continue
			}
			if token.Error == "slow_down" {
				interval += 5 * time.Second
				continue
			}
			return err
		}
		if token.RefreshToken == "" || token.AccessToken == "" || token.ExpiresIn <= 0 {
			return errors.New("invalid YouTube OAuth token response")
		}
		data, err := json.Marshal(struct {
			RefreshToken string `json:"refresh_token"`
		}{token.RefreshToken})
		if err != nil {
			return err
		}
		if err = os.MkdirAll(filepath.Dir(o.path), 0700); err != nil {
			return fmt.Errorf("create YouTube OAuth directory: %w", err)
		}
		f, err := os.OpenFile(o.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return fmt.Errorf("create YouTube OAuth token file: %w", err)
		}
		_, writeErr := f.Write(data)
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
		o.mu.Lock()
		o.refresh = token.RefreshToken
		o.access = token.AccessToken
		o.expires = time.Now().Add(time.Duration(token.ExpiresIn)*time.Second - 30*time.Second)
		o.mu.Unlock()
		return nil
	}
}

// StartYouTubeOAuth starts the device flow only when explicitly enabled and no
// stored refresh token exists. A login never blocks server startup.
func (s *Service) StartYouTubeOAuth() error {
	if s.ytOAuth == nil {
		return nil
	}
	if err := s.ytOAuth.load(); err != nil {
		return err
	}
	if s.ytOAuth.refresh != "" {
		return nil
	}
	go func() {
		err := s.ytOAuth.login(s.ctx, func(link, code string) {
			s.log().Info("YouTube Android VR login: open the verification URL and enter the code", "url", link, "code", code)
		})
		if err != nil {
			if s.ctx.Err() == nil {
				s.log().Warn("YouTube login failed", "error", err)
			}
			return
		}
		s.log().Info("YouTube Android VR login complete", "tokenFile", s.ytOAuth.path)
	}()
	return nil
}
