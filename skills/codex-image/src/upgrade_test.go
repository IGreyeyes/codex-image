package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestChatOnlyInheritsModel(t *testing.T) {
	for _, name := range []string{"HOME", "APPDATA", "XDG_CONFIG_HOME", "USERPROFILE"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("CODEX_IMAGE_DEFAULT_MODEL", "")
	store, err := defaultConfigStore()
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"gpt-image-2.6-sunburst", "gpt-image-2.5-flare", "auto"} {
		opt := panelOptions{Model: model, Size: "1440x2016", Tier: "2K", Ratio: "5:7", Quality: "max", N: 4, Transparent: true}
		if err := savePanelDefaults(store, opt); err != nil || panelDefaults(store) != opt {
			t.Fatal(err, panelDefaults(store))
		}
		for _, op := range []string{"generate", "edit", "generate-batch"} {
			var a commonArgs
			if err := parseCommon(flag.NewFlagSet(op, flag.ContinueOnError), nil, &a); err != nil {
				t.Fatal(err)
			}
			if a.model != model || a.size != "auto" || a.quality != "auto" || a.n != 1 || a.transparent {
				t.Fatalf("%s inherited more than the model", op)
			}
		}
		var explicit commonArgs
		if err := parseCommon(flag.NewFlagSet("generate", flag.ContinueOnError), []string{"--model", "2.6 闪焰", "--size", "4K", "--quality", "xhigh", "--n", "2"}, &explicit); err != nil {
			t.Fatal(err)
		}
		spec, err := imageRequest("cat", settings{}, explicit)
		if err != nil || spec.fields["model"] != "gpt-image-2.6-flare" || spec.fields["quality"] != "xhigh" || spec.payload["size"] != "3840x2160" || spec.payload["n"] != 2 || panelDefaults(store) != opt {
			t.Fatal("explicit override", spec, err)
		}
	}
}

func TestPriorityAndQuality(t *testing.T) {
	ids := []string{"gpt-image-2", "gpt-image-2.5-sunburst", "gpt-image-2.5-flare", "gpt-image-2.6-sunburst", "gpt-image-2.6-flare"}
	for i := len(ids); i > 0; i-- {
		if listedImageModel(ids[:i]) != ids[i-1] {
			t.Fatal(ids[:i])
		}
		for _, q := range []string{"xhigh", "max"} {
			o := panelOptions{Model: ids[i-1], Size: "auto", Quality: q, N: 1}
			if (o.normalize() == nil) != (i > 1) {
				t.Fatal(o)
			}
			if _, err := imageRequest("test", settings{}, o.args()); (err == nil) != (i > 1) {
				t.Fatal("model and quality mismatch", o)
			}
		}
	}
	for _, bad := range []string{"1x1", "1080x1920", "3840x3840", "640x2560", "4096x2048"} {
		o := panelOptions{Model: ids[4], Size: bad, Quality: "auto", N: 1}
		if o.normalize() == nil {
			t.Fatal("accepted invalid size", bad)
		}
	}
}

func TestPreferenceLifecycle(t *testing.T) {
	for _, name := range []string{"AGENTS.md", "AGENTS.override.md"} {
		home := t.TempDir()
		t.Setenv("CODEX_HOME", home)
		path := filepath.Join(home, name)
		before := "\ufeff# 用户规则\r\n保留这段文字"
		if err := os.WriteFile(path, []byte(before), 0600); err != nil {
			t.Fatal(err)
		}
		ui := testPanel(t, "https://example.invalid")
		origin := "http://" + ui.host
		post := func(mode, origin string) int {
			data, _ := json.Marshal(map[string]string{"mode": mode, "path": path})
			return apiRequest(ui, "POST", "/api/preferences", string(data), ui.token, origin).Code
		}
		get := func() string { return apiRequest(ui, "GET", "/api/preferences", "", ui.token, "").Body.String() }
		if !strings.Contains(get(), `"first":true`) || strings.Contains(get(), before) || post("direct", "http://else.invalid") != 403 || post("skip", origin) != 200 || !strings.Contains(get(), `"first":false`) {
			t.Fatal("first run or origin")
		}
		for _, mode := range []string{"direct", "direct", "panel", "default"} {
			if post(mode, origin) != 200 {
				t.Fatal(mode)
			}
			data, _ := os.ReadFile(path)
			if string(data) != before+ruleText(mode, "\r\n") {
				t.Fatalf("unexpected change %q", data)
			}
		}
		edited := before + beginRule + "user" + endRule
		if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
			t.Fatal(err)
		}
		if post("direct", origin) != 409 {
			t.Fatal("overwrote manual changes")
		}
	}
}

func TestReverseFlow(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Model, Instructions string
			Store               *bool
			Stream              bool
			Reasoning           struct{ Effort string }
			Input               []struct{ Content []map[string]string }
		}
		if r.URL.Path != "/v1/responses" || r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "gpt-6.3-astra" || body.Reasoning.Effort != "high" || body.Store == nil || *body.Store || !strings.Contains(body.Instructions, "皮肤和毛发") || !strings.HasPrefix(body.Input[0].Content[1]["image_url"], "data:image/png;base64,") {
			t.Error("unexpected reverse request")
		}
		if !body.Stream || r.Header.Get("Accept") != "text/event-stream" {
			t.Error("existing settings must default to streaming")
		}
		if calls.Load() == 2 {
			http.Error(w, "fixture-panel-test-key", 429)
			return
		}
		if calls.Load() == 3 {
			w.WriteHeader(http.StatusBadGateway)
			io.WriteString(w, `{"error":{"message":"Upstream service temporarily unavailable","root_cause":"The image requires 35560 patches after processing, which exceeds the maximum of 30000. fixture-panel-test-key"}}`)
			return
		}
		io.WriteString(w, `{"status":"completed","output":[{"type":"reasoning"},{"type":"message","content":[{"type":"output_text","text":"{\"prompt\":\"测试成图\",\"analysis\":\"测试分析\"}"}]}]}`)
	}))
	defer srv.Close()
	ui := testPanel(t, srv.URL)
	origin := "http://" + ui.host
	load := func() reverseOptions {
		var out struct{ Options reverseOptions }
		w := apiRequest(ui, "GET", "/api/reverse-settings", "", ui.token, "")
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || !out.Options.valid() {
			t.Fatal("invalid default")
		}
		return out.Options
	}
	opt := load()
	if opt.Language != "中文" || opt.Selected != templateName {
		t.Fatal(opt)
	}
	opt.Templates["new"] = "自定义"
	b, _ := json.Marshal(opt)
	if apiRequest(ui, "POST", "/api/reverse-settings", string(b), ui.token, origin).Code != 200 || load().Templates["new"] != "自定义" || calls.Load() != 0 {
		t.Fatal("templates were not local")
	}
	submit := func(service, nonce string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		form := multipart.NewWriter(&buf)
		form.WriteField("options", string(b))
		form.WriteField("nonce", nonce)
		form.WriteField("service", service)
		f, _ := form.CreateFormFile("image", "test.png")
		f.Write([]byte("\x89PNG\r\n\x1a\nxxxx"))
		form.Close()
		req := httptest.NewRequest("POST", origin+"/api/reverse", &buf)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+ui.token)
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		ui.ServeHTTP(w, req)
		return w
	}
	nonce := ui.panel.nonce
	if submit("https://else.invalid", nonce).Code != 409 || calls.Load() != 0 {
		t.Fatal("service mismatch")
	}
	w := submit(srv.URL+"/v1", nonce)
	if w.Code != 200 || ui.panel.reverse == nil || ui.panel.reverse.Prompt != "测试成图" || ui.panel.reverse.Analysis != "测试分析" || ui.panel.last != nil || ui.panel.start.Prompt != "" || ui.panel.busy {
		t.Fatal(w.Body.String())
	}
	if submit(srv.URL+"/v1", nonce).Code != 409 || calls.Load() != 1 {
		t.Fatal("duplicate")
	}
	w = submit(srv.URL+"/v1", ui.panel.nonce)
	if calls.Load() != 2 || !strings.Contains(w.Body.String(), "429") || strings.Contains(w.Body.String(), "fixture-panel-test-key") || ui.panel.reverse.Prompt != "测试成图" {
		t.Fatal("retry or error leak")
	}
	w = submit(srv.URL+"/v1", ui.panel.nonce)
	var state struct {
		Error   string `json:"reverse_error"`
		Reverse *reverseResult
	}
	if calls.Load() != 3 || json.Unmarshal(w.Body.Bytes(), &state) != nil || state.Reverse == nil || state.Reverse.Prompt != "测试成图" || strings.Contains(w.Body.String(), "fixture-panel-test-key") {
		t.Fatal("retried, discarded previous result or leaked upstream data")
	}
	for _, want := range []string{"分辨率过高", "35560", "30000", "90%", "裁剪", "重新上传"} {
		if !strings.Contains(state.Error, want) {
			t.Errorf("missing %q in %q", want, state.Error)
		}
	}
}
