package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSharingDefaults(t *testing.T) {
	got := Default().Sharing
	if got.Enabled {
		t.Error("sharing is enabled by default; a public link must be a deliberate act")
	}
	if !got.AllowUsers {
		t.Error("users may not share by default once sharing is enabled")
	}
	if got.Lifetime != DefaultSharingLifetime {
		t.Errorf("lifetime = %d, want %d", got.Lifetime, DefaultSharingLifetime)
	}
	if got.Key != "" {
		t.Error("a fresh configuration already carries a sharing key")
	}
}

func TestSharingKeyBytes(t *testing.T) {
	valid := strings.Repeat("ab", 32)

	cases := []struct {
		name    string
		key     string
		wantErr bool
		empty   bool
	}{
		{name: "empty", key: "", empty: true},
		{name: "whitespace", key: "  ", empty: true},
		{name: "valid", key: valid},
		{name: "uppercase", key: strings.ToUpper(valid)},
		{name: "not hex", key: "zz" + valid[2:], wantErr: true},
		{name: "too short", key: strings.Repeat("ab", 16), wantErr: true},
		{name: "too long", key: strings.Repeat("ab", 64), wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Default()
			c.Sharing.Key = tc.key
			key, err := c.SharingKeyBytes()
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.empty {
				if key != nil {
					t.Fatalf("got %d bytes, want nil", len(key))
				}
				return
			}
			if len(key) != 32 {
				t.Fatalf("got %d bytes, want 32", len(key))
			}
		})
	}
}

func TestSharingLifetimeValidation(t *testing.T) {
	for _, lifetime := range []int{-1, 0, MaxSharingLifetime + 1} {
		c := Default()
		c.Sharing.Lifetime = lifetime
		if err := c.Validate(); err == nil {
			t.Errorf("lifetime %d was accepted", lifetime)
		}
	}
	for _, lifetime := range []int{1, DefaultSharingLifetime, MaxSharingLifetime} {
		c := Default()
		c.Sharing.Lifetime = lifetime
		if err := c.Validate(); err != nil {
			t.Errorf("lifetime %d was refused: %v", lifetime, err)
		}
	}
}

func TestSharingKeyValidation(t *testing.T) {
	c := Default()
	c.Sharing.Key = "not-hex"
	if err := c.Validate(); err == nil {
		t.Fatal("a non-hex key was accepted")
	}
	c.Sharing.Key = strings.Repeat("ab", 32)
	if err := c.Validate(); err != nil {
		t.Fatalf("a valid key was refused: %v", err)
	}
	// An enabled installation may still have no key: the server generates one
	// on start when it can save it. Validation must not block that.
	c = Default()
	c.Sharing.Enabled = true
	if err := c.Validate(); err != nil {
		t.Fatalf("enabled sharing without a key was refused: %v", err)
	}
}

func TestSharingSurvivesSaveLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	store, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	key := strings.Repeat("cd", 32)
	if err := store.Update(func(c *Config) error {
		c.Sharing.Enabled = true
		c.Sharing.AllowUsers = false
		c.Sharing.Lifetime = 3600
		c.Sharing.Key = key
		return nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(data), key) {
		t.Fatal("the sharing key was not written to the configuration file")
	}

	reloaded, err := Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	got := reloaded.Get().Sharing
	if !got.Enabled || got.AllowUsers || got.Lifetime != 3600 || got.Key != key {
		t.Fatalf("reloaded sharing = %+v", got)
	}
}

// A configuration from before sharing existed keeps the safe defaults.
func TestSharingDefaultsForOlderConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"frontend_config":{"app_name":"Mine"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := store.Get().Sharing
	if got.Enabled || !got.AllowUsers || got.Lifetime != DefaultSharingLifetime {
		t.Fatalf("sharing defaults = %+v", got)
	}
}
