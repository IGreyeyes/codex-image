package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func testPanel(t *testing.T, service string) *configurationServer {
	t.Helper()
	store := testStore(t)
	if err := store.Save(service, "fixture-panel-test-key"); err != nil {
		t.Fatal(err)
	}
	return &configurationServer{store: store, host: "127.0.0.1:12345", token: randomID(), panel: &imagePanel{start: panelLaunch{OutDir: t.TempDir()}, nonce: randomID()}}
}

func TestPanelDefaultsAreLocal(t *testing.T) {
	ui := testPanel(t, "https://example.invalid")
	origin := "http://" + ui.host
	before, _ := os.ReadFile(ui.store.path)
	defaults := `{"model":"2.6 闪焰","size":"4K","quality":"high","n":2,"transparent":true,"prompt":"private"}`
	for _, req := range []struct {
		token, path, origin string
		code                int
	}{
		{"wrong", "/api/defaults", origin, 401}, {ui.token, "/api/defaults", "https://example.invalid", 403},
		{ui.token, "/api/save", origin, 404}, {ui.token, "/api/reveal-key", origin, 404}, {ui.token, "/api/defaults", origin, 200},
	} {
		w := apiRequest(ui, "POST", req.path, defaults, req.token, req.origin)
		if w.Code != req.code {
			t.Fatal(req.path, w.Code)
		}
	}
	obj := panelDefaults(ui.store)
	data, _ := os.ReadFile(panelDefaultsPath(ui.store))
	after, _ := os.ReadFile(ui.store.path)
	if obj != (panelOptions{Model: "gpt-image-2.6-flare", Size: "3840x2160", N: 2, Quality: "high", Transparent: true}) || bytes.Contains(data, []byte("private")) || !bytes.Equal(before, after) {
		t.Fatal("defaults changed config or leaked other fields")
	}
	w := apiRequest(ui, "POST", "/api/defaults", `{"model":"sora-2","n":7}`, ui.token, origin)
	if w.Code != 400 || panelDefaults(ui.store) != obj {
		t.Fatal("invalid settings became defaults")
	}
}

func TestPanelModelDiscovery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/models" {
			t.Error("expected model list only")
		}
		io.WriteString(w, `{"data":[{"id":"gpt-image-2.6-flare"},{"id":"gpt-image-2.6-flare"},{"id":"grok-imagine-video"},{"id":"gpt-image-2.5"},{"id":"image-fixture-panel-test-key"},{"id":"gemini-3-pro-image-preview"},{"id":"gemini-nano-banana-3"},{"id":"doubao-seedream-5-5-261028"},{"id":"grok-imagine-image-2.0"},{"id":"other/gpt-image-2"}]}`)
	}))
	defer server.Close()
	ui := testPanel(t, server.URL)
	w := apiRequest(ui, "GET", "/api/models", "", ui.token, "")
	var r struct {
		Images []string
		Auto   string
	}
	if json.Unmarshal(w.Body.Bytes(), &r) != nil || len(r.Images) != 2 || r.Auto != "gpt-image-2.6-flare" || strings.Contains(w.Body.String(), "fixture-panel-test-key") {
		t.Fatal("model list incorrect")
	}
}

func TestPanelOpenAIModelsOnly(t *testing.T) {
	ui := testPanel(t, "https://example.invalid")
	for _, id := range []string{"auto", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst", "gpt-image-2", "gpt-image-1-mini", "chatgpt-image-latest", "dall-e-3", "openai/gpt-image-2", "2.6 日耀"} {
		o := panelOptions{Model: id, Size: "2K", Quality: "auto", N: 1}
		if err := o.normalize(); err != nil {
			t.Errorf("rejected %s: %s", id, err)
		}
	}
	for _, id := range []string{"gemini-3-pro-image-preview", "gemini-nano-banana-3", "doubao-seedream-5-5-261028", "grok-imagine-image-2.0", "gpt-image-2-gemini", "fake/gpt-image-2", "grok", "flux-1"} {
		body, _ := json.Marshal(panelOptions{Model: id, Size: "2K", Quality: "auto", N: 1})
		if w := apiRequest(ui, "POST", "/api/defaults", string(body), ui.token, "http://"+ui.host); w.Code != 400 {
			t.Errorf("saved %s", id)
		}
	}
}

func TestPanelLegacyPreferencesDoNotChangeCLI(t *testing.T) {
	ui := testPanel(t, "https://example.invalid")
	t.Setenv("CODEX_IMAGE_DEFAULT_MODEL", "grok-imagine-image-2.0")
	if panelDefaults(ui.store).Model != "auto" || imageDefault() != "grok-imagine-image-2.0" {
		t.Fatal("panel and CLI defaults mixed")
	}
	old := panelOptions{Model: "gemini-3-pro-image-preview", Size: "2160x3840", Quality: "high", N: 2}
	if err := savePanelDefaults(ui.store, old); err != nil {
		t.Fatal(err)
	}
	want := old
	want.Model = "auto"
	if got := panelDefaults(ui.store); got != want {
		t.Fatal("lost non-model preferences", got)
	}
	data, _ := os.ReadFile(panelDefaultsPath(ui.store))
	if !bytes.Contains(data, []byte(old.Model)) {
		t.Fatal("reading preferences rewrote settings")
	}
}

func TestPanelOneSubmissionAndOutput(t *testing.T) {
	var calls atomic.Int32
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 16, 8))); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in map[string]any
		if r.Method != "POST" || r.URL.Path != "/v1/images/generations" || json.NewDecoder(r.Body).Decode(&in) != nil || in["size"] != "3840x2160" || in["quality"] != "high" || in["model"] != "gpt-image-2.6-flare" || in["prompt"] != "studio" || in["background"] != "transparent" || in["output_format"] != "png" {
			t.Error("wrong generation request")
		}
		fmt.Fprintf(w, `{"data":[{"b64_json":"%s"}]}`, base64.StdEncoding.EncodeToString(pngBytes.Bytes()))
	}))
	defer server.Close()
	ui := testPanel(t, server.URL)
	nonce := ui.panel.nonce
	send := func(service string) int {
		var body bytes.Buffer
		wr := multipart.NewWriter(&body)
		wr.WriteField("nonce", nonce)
		wr.WriteField("service", service)
		wr.WriteField("prompt", "studio")
		wr.WriteField("options", `{"model":"2.6 闪焰","size":"4K","quality":"high","n":1,"transparent":true}`)
		wr.Close()
		origin := "http://" + ui.host
		r := httptest.NewRequest("POST", origin+"/api/generate", &body)
		r.Header.Set("Authorization", "Bearer "+ui.token)
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", wr.FormDataContentType())
		w := httptest.NewRecorder()
		ui.ServeHTTP(w, r)
		return w.Code
	}
	if send("https://different.example/v1") != 409 || calls.Load() != 0 {
		t.Fatal("submitted to a changed provider")
	}
	if send(server.URL+"/v1") != 200 || send(server.URL+"/v1") != 409 || calls.Load() != 1 {
		t.Fatal("duplicate submission")
	}
	w := apiRequest(ui, "GET", "/api/output?i=0", "", ui.token, "")
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), pngBytes.Bytes()) || ui.panel.last["actual_size"] != "16x8" {
		t.Fatal("output mismatch")
	}
	if apiRequest(ui, "GET", "/api/output?i=-1", "", ui.token, "").Code != 404 {
		t.Fatal("invalid output index")
	}
}
