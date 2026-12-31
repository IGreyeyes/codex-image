package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestWindowsSandboxAccountNames(t *testing.T) {
	for name, want := range map[string]bool{
		"CodexSandboxOffline": true, `PC\CodexSandboxOnline`: true,
		`desktop\codexsandboxOFFLINE`: true, "Administrator": false,
		`CodexSandboxOffline\Alice`: false, "CodexSandboxOnline2": false,
	} {
		if isSandboxAccount(name) != want {
			t.Errorf("unexpected account detection for %q", name)
		}
	}
}

func TestWindowsSandboxKeepsLocalKeyAndChannel(t *testing.T) {
	s := testStore(t)
	s.vault = platformVault{}
	if err := s.Save("https://old.example", "synthetic-old-key"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	s.windowsSandbox = true
	t.Setenv("CODEX_API_URL", "https://other.example")
	t.Setenv("CODEX_API_KEY", "synthetic-env-key")
	if cfg, err := s.active(true); err != errWindowsSandbox || cfg.APIKey != "" {
		t.Fatal("wrong account read a key or fell back to the environment")
	}
	if v := s.Status(); v["configured"] != false || v["requires_windows_user"] != true || v["skill_dir"] == "" {
		t.Fatal("status failed to identify the account mismatch")
	}
	if err := s.Save("https://new.example", "synthetic-new-key"); err != errWindowsSandbox {
		t.Fatal("direct save was not blocked")
	}
	after, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("sandbox changed the saved configuration")
	}
	if err := s.setChannel("codex"); err != nil {
		t.Fatal(err)
	}
	if v := s.Status(); v["channel"] != "codex" || v["configured"] != true {
		t.Fatal("account mode must work independently of DPAPI")
	}
	s.windowsSandbox = false
	if cfg, err := s.Resolve(true); err != nil || cfg.APIKey != "synthetic-old-key" {
		t.Fatal("returning to the desktop account should not require a new key")
	}
}

func TestWindowsSandboxSetupBlocksRequestsBeforeProvider(t *testing.T) {
	s := testStore(t)
	s.windowsSandbox = true
	ui := &configurationServer{store: s, host: "127.0.0.1:12345", token: randomID()}
	origin := "http://" + ui.host
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a sandboxed configuration request reached the provider")
	}))
	defer provider.Close()
	data, _ := json.Marshal(map[string]any{"api_url": provider.URL, "api_key": "synthetic-secret", "confirm_paid": true, "confirm_unverified": true})
	for _, path := range []string{"status", "api-status", "save", "test", "test-image", "reveal-key"} {
		method, code := "POST", http.StatusForbidden
		if path == "status" {
			method = "GET"
		}
		if path == "status" || path == "api-status" {
			code = http.StatusOK
		}
		w := apiRequest(ui, method, "/api/"+path, string(data), ui.token, origin)
		var result map[string]any
		if w.Code != code || json.Unmarshal(w.Body.Bytes(), &result) != nil || result["requires_windows_user"] != true ||
			result["configured"] != false || strings.Contains(w.Body.String(), "synthetic-secret") {
			t.Fatalf("unsafe or missing account guidance for %s", path)
		}
	}
	if _, err := os.Stat(s.path); !os.IsNotExist(err) {
		t.Fatal("sandbox created a configuration")
	}
	t.Setenv("CODEX_API_URL", provider.URL)
	t.Setenv("CODEX_API_KEY", "synthetic-env-key")
	if cfg, err := s.active(true); err != nil || cfg.Source != "environment" {
		t.Fatal("a complete environment-only configuration should remain usable")
	}
	if w := apiRequest(ui, "POST", "/api/use-codex", "{}", ui.token, origin); w.Code != 200 || s.Status()["channel"] != "codex" {
		t.Fatal("account setup should not require the Windows key store")
	}
}

func TestWindowsDPAPIDiagnostics(t *testing.T) {
	if msg := dpapiError(false, syscall.Errno(0x8009000B)).Error(); !strings.Contains(msg, "加密") || !strings.Contains(msg, "0x8009000B") {
		t.Fatal("missing Windows encryption error code")
	}
	s := testStore(t)
	s.vault = platformVault{}
	if err := s.Save("https://example.com", "synthetic-dpapi-key"); err != nil {
		t.Fatal(err)
	}
	bad := base64.StdEncoding.EncodeToString([]byte("not-a-dpapi-blob"))
	data, _ := json.Marshal(diskConfig{Version: 1, APIURL: "https://example.com", Secret: storedSecret{Kind: "windows-dpapi", Data: bad}})
	if err := os.WriteFile(s.path, data, 0600); err != nil {
		t.Fatal(err)
	}
	status := s.Status()
	msg, _ := status["message"].(string)
	if status["configured"] != false || !strings.Contains(msg, "解密") || !strings.Contains(msg, "DPAPI 0x") ||
		strings.Contains(msg, bad) || strings.Contains(msg, "not-a-dpapi-blob") {
		t.Fatal("Windows decryption diagnostic was lost or exposed input")
	}
}
