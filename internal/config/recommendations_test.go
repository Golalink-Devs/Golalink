package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func loadYAML(t *testing.T, body string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("password: pw\n"+body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestRecommendationSettings(t *testing.T) {
	// A file written before the section existed keeps working.
	c, err := loadYAML(t, "")
	if err != nil || !c.Recommendations.Enabled || !slices.Equal(c.Recommendations.Priority, RecommendationProviders) {
		t.Errorf("defaults = %+v, %v", c.Recommendations, err)
	}
	c, err = loadYAML(t, "recommendations:\n  priority: [deezer, spotify]\n  providers: {youtube: false}\n  maxPerArtist: 1\n")
	r := c.Recommendations
	if err != nil || !slices.Equal(r.Priority, []string{"deezer", "spotify"}) || r.Providers["youtube"] || r.MaxPerArtist != 1 || r.MaxLimit != 50 {
		t.Errorf("settings = %+v, %v", r, err)
	}
	t.Setenv("GOLALINK_RECOMMENDATIONS", "false")
	if c, err = loadYAML(t, ""); err != nil || c.Recommendations.Enabled {
		t.Errorf("the environment did not switch them off: %v", err)
	}
}

func TestInvalidRecommendationSettings(t *testing.T) {
	for body, want := range map[string]string{
		"priority: [napster]":        "unknown provider",
		"priority: [deezer, deezer]": "twice",
		"providers: {napster: true}": "unknown provider",
		"defaultLimit: 60":           "defaultLimit must be between 1 and 50",
		"maxLimit: 101":              "maxLimit",
		"maxSeeds: 0":                "maxSeeds",
		"maxConcurrent: 0":           "maxConcurrent",
		"cacheEntries: 0":            "cacheEntries",
		"{requestTimeoutSeconds: 5}": "providerTimeoutSeconds must be between 1 and 5",
		"cooldownSeconds: -1":        "cooldownSeconds",
		"prority: []":                "prority",
	} {
		if _, err := loadYAML(t, "recommendations:\n  "+body+"\n"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
	}
}

// TestExampleListsTheDefaults keeps config.example.yaml honest: it says it holds
// every option, and it is what people copy.
func TestExampleListsTheDefaults(t *testing.T) {
	b, err := os.ReadFile("../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), `password: ""`, "password: pw", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := Default().Recommendations
	got := c.Recommendations
	for _, name := range RecommendationProviders {
		if !got.Providers[name] {
			t.Errorf("the example does not list %s as enabled", name)
		}
	}
	got.Providers = nil
	if !slices.Equal(got.Priority, want.Priority) {
		t.Errorf("priority = %v", got.Priority)
	}
	got.Priority, want.Priority = nil, nil
	if got.Enabled != want.Enabled || got.DefaultLimit != want.DefaultLimit || got.MaxLimit != want.MaxLimit || got.MaxSeeds != want.MaxSeeds || got.MaxPerArtist != want.MaxPerArtist || got.RequestTimeoutSeconds != want.RequestTimeoutSeconds || got.ProviderTimeoutSeconds != want.ProviderTimeoutSeconds || got.MaxConcurrent != want.MaxConcurrent || got.CacheEntries != want.CacheEntries || got.CacheTTLSeconds != want.CacheTTLSeconds || got.FailureThreshold != want.FailureThreshold || got.CooldownSeconds != want.CooldownSeconds {
		t.Errorf("example %+v\ndefault %+v", got, want)
	}
}
