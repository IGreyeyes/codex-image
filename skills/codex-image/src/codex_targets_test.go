package main

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestAccountTargets(t *testing.T) {
	cases := []struct{ size, ratio, wantSize, wantRatio string }{
		{"auto", "auto", "auto", "auto"},
		{"auto", "9:16", "auto", "9:16"},
		{"auto", "1∶√2", "auto", "1:√2"},
		{"auto", "9：19.5", "auto", "9:19.5"},
		{"1080x1920", "", "1080x1920", "9:16"},
		{"1920x1080", "auto", "1920x1080", "16:9"},
		{"1K", "16:9", "1280x720", "16:9"},
		{"2K", "16:9", "2048x1152", "16:9"},
		{"4K", "9:16", "2160x3840", "9:16"},
		{"4K", "1:1", "2880x2880", "1:1"},
		{"2K", "4:5", "1638x2048", "4:5"},
	}
	for _, v := range cases {
		o := panelOptions{Model: "auto", Size: v.size, Quality: "auto", N: 1, Ratio: v.ratio}
		cli, err := accountTarget(o.args())
		if err != nil || cli.Size != v.wantSize || cli.Ratio != v.wantRatio {
			t.Fatal(v, cli, err)
		}
		if err = o.normalizeFor("codex"); err != nil {
			t.Fatal(v, err)
		}
		panel, err := accountTarget(o.args())
		if err != nil || cli != panel {
			t.Fatal(v, cli, panel, err)
		}
		hints := panel.hints(false)
		if v.wantSize == "auto" && strings.Contains(hints, "像素") {
			t.Fatal("ratio alone requested pixels", hints)
		}
		if v.wantRatio != "auto" && !strings.Contains(hints, v.wantRatio) {
			t.Fatal("ratio missing", hints)
		}
		if v.wantRatio == "auto" && hints != "" {
			t.Fatal("auto must not alter the prompt", hints)
		}
	}
	for _, bad := range []string{"0:1", "1:0", "a:3", "1:2:3", "2:1\nextra", "1:NaN", "-1:1"} {
		if _, e := accountTarget(commonArgs{model: "auto", quality: "auto", size: "auto", ratio: bad}); e == nil {
			t.Fatal(bad)
		}
	}
	if _, e := accountTarget(commonArgs{model: "auto", quality: "auto", size: "1920x1080", ratio: "9:16"}); e == nil {
		t.Fatal("conflicting size and ratio")
	}
	// The API's pixel-grid validation is independent of prompt preferences.
	o := panelOptions{Model: "auto", Quality: "high", N: 1, Size: "1920x1080"}
	if o.normalize() == nil {
		t.Fatal("API grid lost")
	}
}

func TestAccountDetailAndModelPreferences(t *testing.T) {
	for _, q := range []string{"auto", "low", "medium", "high", "xhigh", "max"} {
		a := commonArgs{model: "auto", modelPreference: "2.6 日耀", quality: q, size: "4K", ratio: "16:9", dryRun: true}
		result, err := codexImages("纸船", nil, "", []string{"paper.png"}, a)
		if err != nil || result["model"] != codexLabel || result["channel"] != "codex" {
			t.Fatal(err, result)
		}
		text := result["prompt"].(string)
		for _, want := range []string{"纸船", "gpt-image-2.6-sunburst", "3840×2160", "16:9", detailHints[q]} {
			if !strings.Contains(text, want) {
				t.Fatal(q, want, text)
			}
		}
		if (q == "auto") == strings.Contains(text, "画质偏好为") {
			t.Fatal(text)
		}
	}
	for _, v := range []string{"id-injected\nextra", "unknown", "sora-2", "grok"} {
		if _, err := accountTarget(commonArgs{model: "auto", quality: "high", size: "auto", modelPreference: v}); err == nil {
			t.Fatal(v)
		}
	}
}

func TestAccountPixelAndRatioMeasurements(t *testing.T) {
	target, err := accountTarget(commonArgs{model: "auto", size: "3840x2160", quality: "max", modelPreference: "2.6 日耀"})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		w, h        int
		size, ratio bool
		delta       float64
	}{
		{3840, 2160, true, true, 0}, {1920, 1080, false, true, 0}, {1536, 1024, false, false, 15.625},
	} {
		c := target.measure(v.w, v.h, nil)
		if *c.SizeMatch != v.size || *c.RatioMatch != v.ratio || math.Abs(*c.RatioError-v.delta) > .0001 || len(c.Reported) != 0 {
			t.Fatal(v, c)
		}
	}
	auto, _ := accountTarget(commonArgs{model: "auto", size: "auto", quality: "auto"})
	anySize := auto.measure(1024, 1536, nil)
	if anySize.Ratio != "2:3" || anySize.RatioMatch != nil || anySize.SizeMatch != nil {
		t.Fatal(anySize)
	}
	var item codexItem
	raw := `{"imageMetadata":{"model":"gpt-image-2-codex","quality":"auto","user":"secret","nested":{"key":"secret"},"model_id":"private@example.invalid","image_quality":"secret","effectiveModel":"gpt-image-2.6-flare"}}`
	if err := json.Unmarshal([]byte(raw), &item); err != nil {
		t.Fatal(err)
	}
	check := target.measure(1920, 1080, item.ImageMetadata)
	b, _ := json.Marshal(check)
	if len(check.Reported) != 3 || check.Reported["model"] != "gpt-image-2-codex" || check.Reported["quality"] != "auto" || bytes.Contains(b, []byte("secret")) || bytes.Contains(b, []byte("private")) {
		t.Fatal(string(b))
	}
}

func TestAccountLocalPreviewAndDefaults(t *testing.T) {
	ui := testPanel(t, "https://example.invalid")
	origin := "http://" + ui.host
	call := func(path, data string) (int, string) {
		w := apiRequest(ui, "POST", "/api/"+path, data, ui.token, origin)
		return w.Code, w.Body.String()
	}
	data := `{"model":"auto","model_preference":"gpt-image-2.6-flare","size":"auto","ratio":"9:16","tier":"auto","quality":"max","n":1}`
	if code, _ := call("codex-preview", data); code < 400 {
		t.Fatal("account preference accepted by API")
	}
	if err := ui.store.setChannel("codex"); err != nil {
		t.Fatal(err)
	}
	ui.panel.start.Channel = "codex"
	nonce := ui.panel.nonce
	code, text := call("codex-preview", data)
	if code != 200 || !strings.Contains(text, "竖向") || !strings.Contains(text, "极致") || !strings.Contains(text, "gpt-image-2.6-flare") {
		t.Fatal(code, text)
	}
	if panelDefaults(ui.store).Quality != "auto" || ui.panel.busy || nonce != ui.panel.nonce || ui.panel.last != nil {
		t.Fatal("a local preview must not change state")
	}
	if code, text = call("defaults", data); code != 200 {
		t.Fatal(code, text)
	}
	o := panelDefaults(ui.store)
	if o.Quality != "max" || o.Ratio != "9:16" || o.Size != "auto" || o.Model != "auto" || o.ModelPreference != "gpt-image-2.6-flare" {
		t.Fatal(o)
	}
}
