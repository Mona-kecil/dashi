package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseTrustedNetworks(t *testing.T) {
	got, errParse := ParseTrustedNetworks([]string{"127.0.0.1", "::1", "100.64.0.0/10", "fd7a:115c:a1e0::/48", "::ffff:10.0.0.1"})
	if errParse != nil {
		t.Fatalf("ParseTrustedNetworks() error = %v", errParse)
	}
	want := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("fd7a:115c:a1e0::/48"),
		netip.MustParsePrefix("10.0.0.1/32"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseTrustedNetworks() = %v, want %v", got, want)
	}
}

func TestParseConfigBytesRejectsInvalidTrustedNetworks(t *testing.T) {
	for _, entry := range []string{"not-an-ip", "100.64.0.0/33", "", " 127.0.0.1", "127.0.0.1/"} {
		_, errParse := ParseConfigBytes([]byte("management:\n  trusted-networks: [\"" + entry + "\"]\n"))
		if errParse == nil || !strings.Contains(errParse.Error(), "management.trusted-networks") {
			t.Fatalf("ParseConfigBytes(%q) error = %v, want trusted-networks error", entry, errParse)
		}
	}
}

func TestTrustedNetworksRoundTripThroughLoadAndSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := "management:\n  secret-key: test-secret\n  trusted-networks: [\"127.0.0.1/32\", \"100.64.0.0/10\"]\n"
	if errWrite := os.WriteFile(path, []byte(raw), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	cfg, errLoad := LoadConfig(path)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	want := []string{"127.0.0.1/32", "100.64.0.0/10"}
	if !reflect.DeepEqual(cfg.RemoteManagement.TrustedNetworks, want) {
		t.Fatalf("loaded TrustedNetworks = %v, want %v", cfg.RemoteManagement.TrustedNetworks, want)
	}

	cfg.RemoteManagement.TrustedNetworks = append(cfg.RemoteManagement.TrustedNetworks, "::1/128")
	if errSave := SaveConfigPreserveComments(path, cfg); errSave != nil {
		t.Fatal(errSave)
	}
	saved, _ := os.ReadFile(path)
	if strings.Contains(string(saved), "remote-management") {
		t.Fatalf("saved config used the legacy section:\n%s", saved)
	}
	reloaded, errReload := LoadConfig(path)
	if errReload != nil {
		t.Fatal(errReload)
	}
	want = append(want, "::1/128")
	if !reflect.DeepEqual(reloaded.RemoteManagement.TrustedNetworks, want) {
		t.Fatalf("reloaded TrustedNetworks = %v, want %v", reloaded.RemoteManagement.TrustedNetworks, want)
	}
	if err := ValidateV8Config(saved); err != nil {
		t.Fatalf("v8 API rejected saved config: %v", err)
	}
}
