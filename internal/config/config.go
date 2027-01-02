// Package config loads the node configuration. Files are YAML so they can carry
// comments; JSON is accepted too, because it is a subset of YAML.
package config

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config holds every tunable of the node. Both tags are kept so the same names
// work in YAML files and in the JSON that older deployments already use.
type Config struct {
	Address  string `json:"address" yaml:"address"`
	Password string `json:"password" yaml:"password"`
	// AdminKey unlocks the /v4/admin routes, which suspend and disconnect bots.
	AdminKey string `json:"adminKey" yaml:"adminKey"`

	FFmpeg string `json:"ffmpeg" yaml:"ffmpeg"`

	// ToolsDirectory holds the media helpers downloaded at startup, relative to
	// the working directory.
	ToolsDirectory string `json:"toolsDirectory" yaml:"toolsDirectory"`
	// AutoDownload installs a media helper that is neither on PATH nor already
	// in ToolsDirectory.
	AutoDownload bool `json:"autoDownload" yaml:"autoDownload"`

	// InProcessAudio plays formats that have a decoder built in, instead of
	// decoding them with FFmpeg. FFmpeg still handles every format the built-in
	// decoders do not cover, so turning this off only removes an optimisation.
	InProcessAudio bool `json:"inProcessAudio" yaml:"inProcessAudio"`

	// LyricsSource names the service lyrics are fetched from. A name of none
	// switches lyrics off and stops the node calling anything for them.
	LyricsSource string `json:"lyricsSource" yaml:"lyricsSource"`

	LogLevel  string `json:"logLevel" yaml:"logLevel"`
	LogFormat string `json:"logFormat" yaml:"logFormat"`
	// LogDirectory mirrors the log into daily files inside this directory,
	// relative to the working directory. It defaults to "logs"; set it to an
	// empty string to keep the console as the only output.
	LogDirectory string `json:"logDirectory" yaml:"logDirectory"`
	// LogColor is auto, always or never. Auto colours a terminal and leaves a
	// redirected stream plain.
	LogColor string `json:"logColor" yaml:"logColor"`

	// YTDLP is only a fallback: YouTube and SoundCloud are served natively.
	// Set YTDLPEnabled to false to prove a deployment never shells out.
	YTDLP        string `json:"ytDlp" yaml:"ytDlp"`
	YTDLPEnabled bool   `json:"ytDlpEnabled" yaml:"ytDlpEnabled"`

	YoutubeOAuthEnabled      bool   `json:"youtubeOAuthEnabled" yaml:"youtubeOAuthEnabled"`
	YoutubeOAuthRefreshToken string `json:"youtubeOAuthRefreshToken" yaml:"youtubeOAuthRefreshToken"`
	YoutubeOAuthTokenFile    string `json:"youtubeOAuthTokenFile" yaml:"youtubeOAuthTokenFile"`
	YoutubeAutoPoToken       bool   `json:"youtubeAutoPoToken" yaml:"youtubeAutoPoToken"`
	YoutubeNative            bool   `json:"youtubeNative" yaml:"youtubeNative"`
	YoutubeEndpoint          string `json:"youtubeEndpoint" yaml:"youtubeEndpoint"`
	YoutubeMusicEndpoint     string `json:"youtubeMusicEndpoint" yaml:"youtubeMusicEndpoint"`
	YoutubeClientVersion     string `json:"youtubeClientVersion" yaml:"youtubeClientVersion"`
	// YoutubePoToken is a Proof of Origin token generated outside the node, for
	// example by a BotGuard attestation. It is session-bound, so it is only
	// accepted together with the YoutubeVisitorData it was generated for.
	YoutubePoToken     string `json:"youtubePoToken" yaml:"youtubePoToken"`
	YoutubeVisitorData string `json:"youtubeVisitorData" yaml:"youtubeVisitorData"`
	// YoutubePoTokenProvider is the bgutil HTTP provider used by yt-dlp.
	YoutubePoTokenProvider string `json:"youtubePoTokenProvider" yaml:"youtubePoTokenProvider"`
	// YoutubeCookies is a path to a Netscape-format cookie file for yt-dlp.
	YoutubeCookies string `json:"youtubeCookies" yaml:"youtubeCookies"`

	SoundCloudNative            bool   `json:"soundcloudNative" yaml:"soundcloudNative"`
	SoundCloudAPIEndpoint       string `json:"soundcloudApiEndpoint" yaml:"soundcloudApiEndpoint"`
	SoundCloudWebEndpoint       string `json:"soundcloudWebEndpoint" yaml:"soundcloudWebEndpoint"`
	SoundCloudClientID          string `json:"soundcloudClientId" yaml:"soundcloudClientId"`
	SoundCloudClientIDTTLSecond int    `json:"soundcloudClientIdTtlSeconds" yaml:"soundcloudClientIdTtlSeconds"`

	BilibiliSESSDATA string `json:"bilibiliSessdata" yaml:"bilibiliSessdata"`

	SpotifyClientID     string `json:"spotifyClientId" yaml:"spotifyClientId"`
	SpotifyClientSecret string `json:"spotifyClientSecret" yaml:"spotifyClientSecret"`
	SpotifyRefreshToken string `json:"spotifyRefreshToken" yaml:"spotifyRefreshToken"`
	SpotifyMarket       string `json:"spotifyMarket" yaml:"spotifyMarket"`

	DeezerAPIEndpoint string `json:"deezerApiEndpoint" yaml:"deezerApiEndpoint"`

	AppleMusicDeveloperToken string `json:"appleMusicDeveloperToken" yaml:"appleMusicDeveloperToken"`
	AppleMusicStorefront     string `json:"appleMusicStorefront" yaml:"appleMusicStorefront"`

	// Filters maps a filter name to whether clients may use it, the way the
	// reference implementation's config does. A filter that is absent from the
	// map stays enabled; listing it as false makes PATCH player refuse it.
	Filters map[string]bool `json:"filters" yaml:"filters"`

	AllowPrivateNetworks bool `json:"allowPrivateNetworks" yaml:"allowPrivateNetworks"`

	MaxPlayers         int `json:"maxPlayers" yaml:"maxPlayers"`
	MaxSessions        int `json:"maxSessions" yaml:"maxSessions"`
	MaxConcurrentLoads int `json:"maxConcurrentLoads" yaml:"maxConcurrentLoads"`
	MaxPlaylistTracks  int `json:"maxPlaylistTracks" yaml:"maxPlaylistTracks"`
	SearchResults      int `json:"searchResults" yaml:"searchResults"`

	CacheEntries    int `json:"cacheEntries" yaml:"cacheEntries"`
	CacheTTLSeconds int `json:"cacheTtlSeconds" yaml:"cacheTtlSeconds"`

	LoadTimeoutSeconds  int `json:"loadTimeoutSeconds" yaml:"loadTimeoutSeconds"`
	PlayerUpdateSeconds int `json:"playerUpdateSeconds" yaml:"playerUpdateSeconds"`
	StatsSeconds        int `json:"statsSeconds" yaml:"statsSeconds"`
	EventBuffer         int `json:"eventBuffer" yaml:"eventBuffer"`
	OpusBitrate         int `json:"opusBitrate" yaml:"opusBitrate"`

	// Webhook posts node events to an external endpoint.
	Webhook Webhook `json:"webhook" yaml:"webhook"`

	MiddleWare Middleware `json:"middleware" yaml:"middleware"`

	Recommendations Recommendations `json:"recommendations" yaml:"recommendations"`
}

// Recommendations configures the engine behind /v4/recommendations.
type Recommendations struct {
	Enabled bool `json:"enabled" yaml:"enabled"`
	// Priority is the order providers are tried in. A provider it leaves out
	// comes after the ones it names.
	Priority []string `json:"priority" yaml:"priority"`
	// Providers switches individual providers off. Like Filters, one that is
	// absent stays enabled.
	Providers map[string]bool `json:"providers" yaml:"providers"`

	DefaultLimit int `json:"defaultLimit" yaml:"defaultLimit"`
	MaxLimit     int `json:"maxLimit" yaml:"maxLimit"`
	MaxSeeds     int `json:"maxSeeds" yaml:"maxSeeds"`
	MaxPerArtist int `json:"maxPerArtist" yaml:"maxPerArtist"`

	RequestTimeoutSeconds  int `json:"requestTimeoutSeconds" yaml:"requestTimeoutSeconds"`
	ProviderTimeoutSeconds int `json:"providerTimeoutSeconds" yaml:"providerTimeoutSeconds"`
	MaxConcurrent          int `json:"maxConcurrent" yaml:"maxConcurrent"`

	CacheEntries    int `json:"cacheEntries" yaml:"cacheEntries"`
	CacheTTLSeconds int `json:"cacheTtlSeconds" yaml:"cacheTtlSeconds"`

	// FailureThreshold consecutive failures rest a provider for CooldownSeconds.
	FailureThreshold int `json:"failureThreshold" yaml:"failureThreshold"`
	CooldownSeconds  int `json:"cooldownSeconds" yaml:"cooldownSeconds"`
}

// Webhook describes where node events are posted. An endpoint that is a Discord
// webhook is sent an embed; any other endpoint is sent the event itself.
type Webhook struct {
	Enable bool   `json:"enable" yaml:"enable"`
	URL    string `json:"url" yaml:"url"`
	Key    string `json:"key" yaml:"key"`
	// StateLatencySeconds is how long the node waits between reports on the
	// state of every player. Clients keep receiving their own playerUpdate; this
	// is the node-wide summary, so the interval is a latency rather than a tick.
	// Zero turns the report off, leaving the endpoint carrying only events.
	StateLatencySeconds int `json:"stateLatencySeconds" yaml:"stateLatencySeconds"`
}

type Middleware struct {
	AllowedIPs     []string `json:"allowedIPs" yaml:"allowedIPs"`
	TrustedProxies []string `json:"trustedProxies" yaml:"trustedProxies"`
}

// LogLevels, LogFormats and LogColors are the accepted values for the logging
// settings.
var (
	LogLevels  = []string{"debug", "info", "warn", "error"}
	LogFormats = []string{"text", "json"}
	LogColors  = []string{"auto", "always", "never"}
	// LyricsSources are the accepted values for the lyrics setting.
	LyricsSources = []string{"lrclib", "none"}
	// RecommendationProviders are the providers of the recommendation engine, in
	// their default order.
	RecommendationProviders = []string{"spotify", "youtubemusic", "applemusic", "deezer", "soundcloud", "youtube"}
)

func Default() Config {
	return Config{
		Address:                     "127.0.0.1:2333",
		FFmpeg:                      "ffmpeg",
		ToolsDirectory:              ".tools",
		AutoDownload:                false,
		InProcessAudio:              true,
		LyricsSource:                "lrclib",
		LogLevel:                    "info",
		LogFormat:                   "text",
		LogColor:                    "auto",
		LogDirectory:                "logs",
		YTDLP:                       "yt-dlp",
		YTDLPEnabled:                true,
		YoutubeNative:               true,
		YoutubeAutoPoToken:          true,
		YoutubeOAuthTokenFile:       ".tools/youtube-vr-oauth.json",
		YoutubeEndpoint:             "https://youtubei.googleapis.com",
		YoutubeMusicEndpoint:        "https://music.youtube.com",
		SoundCloudNative:            true,
		SoundCloudAPIEndpoint:       "https://api-v2.soundcloud.com",
		SoundCloudWebEndpoint:       "https://soundcloud.com",
		SoundCloudClientIDTTLSecond: 21600,
		SpotifyMarket:               "US",
		DeezerAPIEndpoint:           "https://api.deezer.com",
		AppleMusicStorefront:        "US",
		MaxPlayers:                  100,
		MaxSessions:                 100,
		MaxConcurrentLoads:          8,
		MaxPlaylistTracks:           100,
		SearchResults:               5,
		CacheEntries:                1024,
		CacheTTLSeconds:             300,
		LoadTimeoutSeconds:          30,
		PlayerUpdateSeconds:         5,
		StatsSeconds:                60,
		EventBuffer:                 256,
		Webhook:                     Webhook{StateLatencySeconds: 5},
		MiddleWare: Middleware{
			AllowedIPs:     []string{},
			TrustedProxies: []string{},
		},
		OpusBitrate: 128000,
		Recommendations: Recommendations{
			Enabled:                true,
			Priority:               slices.Clone(RecommendationProviders),
			DefaultLimit:           10,
			MaxLimit:               50,
			MaxSeeds:               5,
			MaxPerArtist:           2,
			RequestTimeoutSeconds:  12,
			ProviderTimeoutSeconds: 6,
			MaxConcurrent:          4,
			CacheEntries:           512,
			CacheTTLSeconds:        300,
			FailureThreshold:       3,
			CooldownSeconds:        60,
		},
	}
}

// Candidates are the file names Discover looks for, in order.
var Candidates = []string{"config.yaml", "config.yml", "config.json"}

// Discover returns the configuration file to load. An explicit path is used as
// given; otherwise the first conventional name present in the working directory
// is used, so an unpacked release starts with no arguments. An empty result means
// there is no file and the defaults plus the environment decide everything.
func Discover(path string) string {
	if path != "" {
		return path
	}
	for _, name := range Candidates {
		if info, err := os.Stat(name); err == nil && !info.IsDir() {
			return name
		}
	}
	return ""
}

func Load(path string) (Config, error) {
	c := Default()
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return c, err
		}
		defer f.Close()
		// YAML also parses JSON, so an existing config.json keeps working.
		d := yaml.NewDecoder(io.LimitReader(f, 1<<20))
		d.KnownFields(true)
		if err = d.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
			return c, err
		}
		var trailing any
		if err = d.Decode(&trailing); !errors.Is(err, io.EOF) {
			return c, errors.New("configuration must contain one YAML document")
		}
	}
	for key, dest := range map[string]*string{
		"GOLALINK_ADDRESS":                     &c.Address,
		"GOLALINK_PASSWORD":                    &c.Password,
		"GOLALINK_ADMIN_KEY":                   &c.AdminKey,
		"GOLALINK_FFMPEG":                      &c.FFmpeg,
		"GOLALINK_TOOLS_DIRECTORY":             &c.ToolsDirectory,
		"GOLALINK_LOG_LEVEL":                   &c.LogLevel,
		"GOLALINK_LOG_FORMAT":                  &c.LogFormat,
		"GOLALINK_LOG_DIRECTORY":               &c.LogDirectory,
		"GOLALINK_LOG_COLOR":                   &c.LogColor,
		"GOLALINK_YTDLP":                       &c.YTDLP,
		"GOLALINK_YOUTUBE_ENDPOINT":            &c.YoutubeEndpoint,
		"GOLALINK_YOUTUBE_MUSIC_ENDPOINT":      &c.YoutubeMusicEndpoint,
		"GOLALINK_YOUTUBE_OAUTH_REFRESH_TOKEN": &c.YoutubeOAuthRefreshToken,
		"GOLALINK_YOUTUBE_OAUTH_TOKEN_FILE":    &c.YoutubeOAuthTokenFile,
		"GOLALINK_YOUTUBE_CLIENT_VERSION":      &c.YoutubeClientVersion,
		"GOLALINK_YOUTUBE_PO_TOKEN":            &c.YoutubePoToken,
		"GOLALINK_YOUTUBE_VISITOR_DATA":        &c.YoutubeVisitorData,
		"GOLALINK_YOUTUBE_PO_TOKEN_PROVIDER":   &c.YoutubePoTokenProvider,
		"GOLALINK_YOUTUBE_COOKIES":             &c.YoutubeCookies,
		"GOLALINK_SOUNDCLOUD_API_ENDPOINT":     &c.SoundCloudAPIEndpoint,
		"GOLALINK_SOUNDCLOUD_WEB_ENDPOINT":     &c.SoundCloudWebEndpoint,
		"GOLALINK_SOUNDCLOUD_CLIENT_ID":        &c.SoundCloudClientID,
		"GOLALINK_BILIBILI_SESSDATA":           &c.BilibiliSESSDATA,
		"GOLALINK_DEEZER_API_ENDPOINT":         &c.DeezerAPIEndpoint,
		"GOLALINK_APPLE_MUSIC_DEVELOPER_TOKEN": &c.AppleMusicDeveloperToken,
		"GOLALINK_APPLE_MUSIC_STOREFRONT":      &c.AppleMusicStorefront,
		"SPOTIFY_CLIENT_ID":                    &c.SpotifyClientID,
		"SPOTIFY_CLIENT_SECRET":                &c.SpotifyClientSecret,
		"SPOTIFY_REFRESH_TOKEN":                &c.SpotifyRefreshToken,
		"SPOTIFY_MARKET":                       &c.SpotifyMarket,
		"GOLALINK_LYRICS_SOURCE":               &c.LyricsSource,
		"GOLALINK_WEBHOOK_URL":                 &c.Webhook.URL,
		"GOLALINK_WEBHOOK_KEY":                 &c.Webhook.Key,
	} {
		if v, ok := os.LookupEnv(key); ok {
			*dest = v
		}
	}
	for key, dest := range map[string]*bool{
		"GOLALINK_YOUTUBE_NATIVE":        &c.YoutubeNative,
		"GOLALINK_YOUTUBE_OAUTH_ENABLED": &c.YoutubeOAuthEnabled,
		"GOLALINK_YOUTUBE_AUTO_PO_TOKEN": &c.YoutubeAutoPoToken,
		"GOLALINK_SOUNDCLOUD":            &c.SoundCloudNative,
		"GOLALINK_YTDLP_ENABLED":         &c.YTDLPEnabled,
		"GOLALINK_AUTO_DOWNLOAD":         &c.AutoDownload,
		"GOLALINK_IN_PROCESS_AUDIO":      &c.InProcessAudio,
		"GOLALINK_PRIVATE_NETWORKS":      &c.AllowPrivateNetworks,
		"GOLALINK_WEBHOOK_ENABLED":       &c.Webhook.Enable,
		"GOLALINK_RECOMMENDATIONS":       &c.Recommendations.Enabled,
	} {
		if v, ok := os.LookupEnv(key); ok {
			*dest = !(v == "0" || strings.EqualFold(v, "false"))
		}
	}
	return c, c.Validate()
}

func (c Config) Validate() error {
	if c.Password == "" {
		return errors.New("set GOLALINK_PASSWORD or password in config")
	}
	if c.Address == "" {
		return errors.New("address is required")
	}
	if c.AdminKey != "" && c.AdminKey == c.Password {
		return errors.New("adminKey must differ from password")
	}
	if c.Webhook.Key != "" && (c.Webhook.Key == c.AdminKey || c.Webhook.Key == c.Password) {
		return errors.New("webhookKey must differ from password or adminKey")
	}
	if c.AutoDownload && c.ToolsDirectory == "" {
		return errors.New("toolsDirectory is required while autoDownload is on")
	}
	if !oneOf(c.LyricsSource, LyricsSources) {
		return fmt.Errorf("lyricsSource must be one of %s", strings.Join(LyricsSources, ", "))
	}
	if !oneOf(c.LogLevel, LogLevels) {
		return fmt.Errorf("logLevel must be one of %s", strings.Join(LogLevels, ", "))
	}
	if !oneOf(c.LogFormat, LogFormats) {
		return fmt.Errorf("logFormat must be one of %s", strings.Join(LogFormats, ", "))
	}
	if !oneOf(c.LogColor, LogColors) {
		return fmt.Errorf("logColor must be one of %s", strings.Join(LogColors, ", "))
	}
	if c.Webhook.Enable && strings.TrimSpace(c.Webhook.URL) == "" {
		return errors.New("webhook.url is required while webhook is enabled")
	}
	if c.Webhook.StateLatencySeconds < 0 || c.Webhook.StateLatencySeconds > 100000 {
		return errors.New("webhook.stateLatencySeconds must be between 0 and 100000")
	}
	if slices.Contains(c.MiddleWare.AllowedIPs, "*") {
		c.MiddleWare.AllowedIPs = []string{}
	}
	if slices.Contains(c.MiddleWare.TrustedProxies, "*") {
		c.MiddleWare.TrustedProxies = []string{}
	}
	if u := strings.TrimSpace(c.Webhook.URL); u != "" {
		parsed, err := url.Parse(u)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return errors.New("webhook.url must be an http or https URL")
		}
	}
	if c.YoutubeNative && (c.YoutubeEndpoint == "" || c.YoutubeMusicEndpoint == "") {
		return errors.New("youtubeEndpoint and youtubeMusicEndpoint are required while youtubeNative is on")
	}
	if c.YoutubeOAuthEnabled && c.YoutubeOAuthTokenFile == "" && c.YoutubeOAuthRefreshToken == "" {
		return errors.New("youtubeOAuthTokenFile or youtubeOAuthRefreshToken is required when OAuth is enabled")
	}
	if (c.YoutubePoToken == "") != (c.YoutubeVisitorData == "") {
		return errors.New("youtubePoToken and youtubeVisitorData must both be set")
	}
	for name, value := range map[string]string{"youtubePoToken": c.YoutubePoToken, "youtubeVisitorData": c.YoutubeVisitorData} {
		if !tokenSafe(value) {
			return fmt.Errorf("%s must be a single token without spaces or separators", name)
		}
	}
	if u := c.YoutubePoTokenProvider; u != "" {
		parsed, err := url.Parse(u)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || strings.ContainsAny(u, ";,\r\n") {
			return errors.New("youtubePoTokenProvider must be an http or https URL without credentials or separators")
		}
	}
	if c.SoundCloudNative && (c.SoundCloudAPIEndpoint == "" || c.SoundCloudWebEndpoint == "") {
		return errors.New("soundcloudApiEndpoint and soundcloudWebEndpoint are required while soundcloudNative is on")
	}
	if value := c.BilibiliSESSDATA; value != "" {
		cookie := http.Cookie{Name: "SESSDATA", Value: value}
		if strings.HasPrefix(value, "SESSDATA=") || strings.Contains(value, " ") || cookie.Valid() != nil {
			return errors.New("bilibiliSessdata must contain only the Bilibili SESSDATA cookie value")
		}
	}
	for k, v := range map[string]int{"maxPlayers": c.MaxPlayers, "maxSessions": c.MaxSessions, "maxConcurrentLoads": c.MaxConcurrentLoads, "maxPlaylistTracks": c.MaxPlaylistTracks, "searchResults": c.SearchResults, "cacheEntries": c.CacheEntries, "cacheTtlSeconds": c.CacheTTLSeconds, "loadTimeoutSeconds": c.LoadTimeoutSeconds, "playerUpdateSeconds": c.PlayerUpdateSeconds, "statsSeconds": c.StatsSeconds, "eventBuffer": c.EventBuffer, "soundcloudClientIdTtlSeconds": c.SoundCloudClientIDTTLSecond} {
		if v < 1 || v > 100000 {
			return fmt.Errorf("%s must be between 1 and 100000", k)
		}
	}
	if c.OpusBitrate < 16000 || c.OpusBitrate > 256000 {
		return errors.New("opusBitrate must be 16000..256000")
	}
	if (c.SpotifyClientID == "") != (c.SpotifyClientSecret == "") {
		return errors.New("Spotify client ID and secret must both be set")
	}
	if c.SpotifyRefreshToken != "" && c.SpotifyClientID == "" {
		return errors.New("Spotify refresh token requires the application client ID and secret")
	}
	if c.SpotifyClientID != "" && c.SpotifyMarket == "" {
		return errors.New("spotifyMarket is required when Spotify credentials are set")
	}
	if !ValidAppleMusicStorefront(c.AppleMusicStorefront) {
		return errors.New("appleMusicStorefront must be a two-letter country code")
	}
	if !appleMusicToken.MatchString(c.AppleMusicDeveloperToken) {
		return errors.New("appleMusicDeveloperToken must be a single developer token without the Bearer prefix")
	}
	return c.Recommendations.validate()
}

func (r Recommendations) validate() error {
	known := strings.Join(RecommendationProviders, ", ")
	for i, name := range r.Priority {
		if !slices.Contains(RecommendationProviders, name) {
			return fmt.Errorf("recommendations.priority: unknown provider %q; expected %s", name, known)
		}
		if slices.Contains(r.Priority[:i], name) {
			return fmt.Errorf("recommendations.priority lists %q twice", name)
		}
	}
	for name := range r.Providers {
		if !slices.Contains(RecommendationProviders, name) {
			return fmt.Errorf("recommendations.providers: unknown provider %q; expected %s", name, known)
		}
	}
	for _, v := range []struct {
		name       string
		value, max int
	}{
		{"maxLimit", r.MaxLimit, 100},
		{"defaultLimit", r.DefaultLimit, r.MaxLimit},
		{"maxSeeds", r.MaxSeeds, 20},
		{"maxPerArtist", r.MaxPerArtist, 100},
		{"requestTimeoutSeconds", r.RequestTimeoutSeconds, 120},
		{"providerTimeoutSeconds", r.ProviderTimeoutSeconds, r.RequestTimeoutSeconds},
		{"maxConcurrent", r.MaxConcurrent, 64},
		{"cacheEntries", r.CacheEntries, 10000},
		{"cacheTtlSeconds", r.CacheTTLSeconds, 3600},
		{"failureThreshold", r.FailureThreshold, 100},
		{"cooldownSeconds", r.CooldownSeconds, 3600},
	} {
		if v.value < 1 || v.value > v.max {
			return fmt.Errorf("recommendations.%s must be between 1 and %d", v.name, v.max)
		}
	}
	return nil
}

var appleMusicToken = regexp.MustCompile(`^[A-Za-z0-9._-]*$`)
var appleMusicStorefront = regexp.MustCompile(`^[A-Za-z]{2}$`)

// ValidAppleMusicStorefront checks country codes from both config and share URLs.
func ValidAppleMusicStorefront(code string) bool {
	return appleMusicStorefront.MatchString(code)
}

// tokenSafe accepts the base64 and base64url alphabets plus URL escapes. The
// token is placed in a query string and in a yt-dlp extractor argument, where a
// separator such as ";", "," or "&" would change what is being sent.
func tokenSafe(v string) bool {
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("-_=%+/", r):
		default:
			return false
		}
	}
	return true
}

func oneOf(v string, allowed []string) bool {
	for _, a := range allowed {
		if strings.EqualFold(strings.TrimSpace(v), a) {
			return true
		}
	}
	return false
}

func (c Config) LoadTimeout() time.Duration { return time.Duration(c.LoadTimeoutSeconds) * time.Second }

// SoundCloudClientIDTTL is how long a scraped SoundCloud client id is reused
// before it is fetched again.
func (c Config) SoundCloudClientIDTTL() time.Duration {
	return time.Duration(c.SoundCloudClientIDTTLSecond) * time.Second
}
