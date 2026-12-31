package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChannelSwitchAndIsolation(t *testing.T) {
	p := testPanel(t, "https://example.invalid")
	s := p.store
	before, _ := os.ReadFile(s.path)
	api := panelOptions{Model: "gpt-image-2.6-sunburst", Size: "2048x2048", N: 3, Quality: "max"}
	if err := savePanelDefaults(s, api); err != nil {
		t.Fatal(err)
	}
	if s.Status()["channel"] != "api" {
		t.Fatal("upgrades must keep using API")
	}
	cfg := &configurationServer{store: s, host: p.host, token: randomID()}
	for _, origin := range []string{"https://example.invalid", "http://" + p.host} {
		w := apiRequest(cfg, "POST", "/api/use-codex", "{}", cfg.token, origin)
		if (w.Code == 200) != (origin == "http://"+p.host) {
			t.Fatal(origin, w.Code)
		}
	}
	t.Setenv("CODEX_IMAGE_DEFAULT_MODEL", "gpt-image-2.6-flare")
	if v, err := s.active(true); err != nil || v.Source != "codex" || v.APIURL != "" || v.APIKey != "" {
		t.Fatal("account mode borrowed an API credential")
	}
	if s.Status()["channel"] != "codex" || s.Status()["api_url"] != nil {
		t.Fatal(s.Status())
	}
	if _, err := p.panelService("https://example.invalid/v1"); err == nil {
		t.Fatal("stale API panel allowed")
	}
	p.panel.start.Channel = "codex"
	if _, err := p.panelService("codex"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.panelService("https://example.invalid/v1"); err == nil {
		t.Fatal("changed service allowed")
	}
	pref := panelDefaults(s)
	if pref.Model != "auto" || pref.N != 1 || pref.Size != "auto" {
		t.Fatal(pref)
	}
	pref.N = 2
	if err := savePanelDefaults(s, pref); err != nil || panelDefaults(s) != pref {
		t.Fatal("account default save failed")
	}
	if err := s.setChannel("api"); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(s.path)
	if !bytes.Equal(before, after) || panelDefaults(s) != api {
		t.Fatal("API settings were modified")
	}
	if _, err := p.panelService("codex"); err == nil {
		t.Fatal("stale account panel allowed")
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(s.path), "channel.txt"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.active(true); err == nil {
		t.Fatal("corrupt channel must not fall back to the API")
	}
}

func TestCodexNoKeyDryRun(t *testing.T) {
	for _, k := range []string{"APPDATA", "USERPROFILE", "HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(k, t.TempDir())
	}
	s, e := defaultConfigStore()
	if e != nil || s.setChannel("codex") != nil {
		t.Fatal(e)
	}
	t.Setenv("CODEX_API_KEY", "unpaired")
	args := commonArgs{dryRun: true, channel: "codex", model: "auto", size: "1280x720", quality: "high", transparent: true, n: 1, timeout: time.Minute, maxAttempts: 1}
	v, e := generate("白猫", filepath.Join(t.TempDir(), "out.png"), args)
	if e != nil || v["channel"] != "codex" || v["endpoint"] != nil {
		t.Fatal(v, e)
	}
	for _, word := range []string{"白猫", "透明", "高清", "横向", "1280×720"} {
		if !strings.Contains(v["prompt"].(string), word) {
			t.Fatal(v)
		}
	}
	args.model = "gpt-image-2.6-sunburst"
	if _, err := generate("abc", "out.png", args); err == nil {
		t.Fatal("cannot promise exact model")
	}
	args.model = "auto"
	if _, err := codexImages("abc", nil, "mask.png", nil, args); err == nil {
		t.Fatal("ignored mask")
	}
	if err := s.setChannel("api"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_API_URL", "https://example.invalid")
	if _, e := args.settings(); e == nil {
		t.Fatal("switched during batch")
	}
}

func fakeCodex(lines string) (*codexClient, *bytes.Buffer) {
	in := &bytes.Buffer{}
	return &codexClient{in: in, out: bufio.NewScanner(strings.NewReader(lines))}, in
}

func TestCodexCheckNeverStartsATurn(t *testing.T) {
	for _, c := range []struct {
		account, enabled string
		ok               bool
	}{
		{"null", "true", false}, {`{"type":"apiKey"}`, "true", false}, {`{"type":"chatgpt"}`, "false", false}, {`{"type":"chatgpt","email":"private@example.invalid"}`, "true", true},
	} {
		client, in := fakeCodex(`{"id":1,"result":{}}
{"id":2,"result":{"account":` + c.account + `}}
{"id":3,"result":{"imageGeneration":` + c.enabled + `}}
`)
		err := client.initialize(false)
		if (err == nil) != c.ok || strings.Contains(in.String(), "turn/start") || strings.Contains(in.String(), "private@example.invalid") {
			t.Fatal(err, in)
		}
	}
	c, _ := fakeCodex(`{"id":1,"error":{"code":-32603,"message":"secret"}}`)
	if err := c.initialize(false); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("raw server error exposed")
	}
}

func TestCodexImageCompletion(t *testing.T) {
	const prefix = `{"id":1,"result":{"modelProvider":"openai","thread":{"id":"t"}}}
{"id":2,"result":{"turn":{"id":"r"}}}
{"method":"item/completed","params":{"threadId":"unrelated","item":{"type":"imageGeneration","status":"completed","result":"unexpected"}}}
`
	const end = `{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"r","status":"completed"}}}`
	for _, c := range []struct {
		item        string
		reverse, ok bool
	}{
		{`{"type":"agentMessage","text":"image.png"}`, false, false},
		{`{"type":"imageGeneration","status":"failed"}`, false, false},
		{`{"type":"imageGeneration","status":"completed","result":"ok"}`, false, true},
		{`{"type":"agentMessage","text":"structured response"}`, true, true},
	} {
		client, in := fakeCodex(prefix + `{"method":"item/completed","params":{"threadId":"t","turnId":"r","item":` + c.item + `}}
` + end)
		item, err := client.turn(t.TempDir(), "test", "fixture", []string{"ref.png"}, c.reverse)
		if (err == nil) != c.ok || item.Result == "unexpected" {
			t.Fatal(item, err)
		}
		if strings.Contains(in.String(), "outputSchema") != c.reverse {
			t.Fatal(in)
		}
		for _, need := range []string{`"sandbox":"read-only"`, `"ephemeral":true`, `"localImage"`} {
			if !strings.Contains(in.String(), need) {
				t.Fatal(in)
			}
		}
	}
	client, in := fakeCodex(`{"id":1,"result":{"modelProvider":"other","thread":{"id":"t"}}}`)
	if _, e := client.turn(t.TempDir(), "x", "private", nil, false); e == nil || strings.Contains(in.String(), "private") {
		t.Fatal("forwarded prompt to different service")
	}
}

func TestCodexImageBytes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 4, 7))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(buf.Bytes())
	for _, input := range []string{encoded, "data:image/png;base64," + encoded} {
		data, err := codexBytes(codexItem{Result: input})
		if err != nil || !bytes.Equal(data, buf.Bytes()) {
			t.Fatal("inline result", err)
		}
	}
	if _, err := codexBytes(codexItem{Result: "YWJj"}); err == nil {
		t.Fatal("invalid PNG accepted")
	}
	for _, name := range []string{"generated_images", "outside"} {
		dir := filepath.Join(home, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "img.png")
		if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := codexBytes(codexItem{SavedPath: path})
		if (err == nil) != (name == "generated_images") {
			t.Fatal("saved path", name, err)
		}
	}
}

func TestBetaUpdates(t *testing.T) {
	if !newer("1.2.0", "1.2.0-beta.1") || newer("1.2.0-beta.2", "1.2.0-beta.1") || newer("1.1.1", "1.2.0-beta.1") {
		t.Fatal("beta to stable update ordering")
	}
}
