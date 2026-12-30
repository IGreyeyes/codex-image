package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTransparencyRequestAndVerification(t *testing.T) {
	args := commonArgs{model: "2.6 日耀", size: "auto", quality: "auto", n: 2, dryRun: true}
	regular, err := imageRequest("figure", settings{}, args)
	if err != nil || regular.payload["background"] != nil || regular.fields["output_format"] != "" {
		t.Fatal("changed existing image defaults")
	}
	args.transparent = true
	spec, err := imageRequest("figure", settings{}, args)
	if err != nil || spec.fields["background"] != "transparent" || spec.fields["output_format"] != "png" || spec.payload["background"] != "transparent" || spec.payload["size"] != "auto" {
		t.Fatal("missing parameters for edit or generation")
	}
	pic := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	pic.SetNRGBA(0, 0, color.NRGBA{R: 200, A: 255})
	pic.SetNRGBA(1, 0, color.NRGBA{G: 100, A: 128})
	var a, b bytes.Buffer
	if err = png.Encode(&a, pic); err != nil {
		t.Fatal(err)
	}
	pic.SetNRGBA(1, 0, color.NRGBA{G: 100, A: 255})
	if err = png.Encode(&b, pic); err != nil {
		t.Fatal(err)
	}
	result := spec.result([][]byte{a.Bytes(), b.Bytes()}, []string{"a.png", "b.png"})
	checks := result["transparency"].([]string)
	if checks[0] != "transparent" || checks[1] != "opaque" || !strings.Contains(result["warning"].(string), "第 2 张没有透明像素") {
		t.Fatal(result)
	}
	if verifyTransparentPNG(nil, image.Config{}, "jpeg") != "not_png" {
		t.Fatal("non-PNG accepted")
	}
}

func TestMediaSizeAndGrok(t *testing.T) {
	args := commonArgs{model: "二点六 日耀", size: "两Ｋ", n: 2, quality: "high", dryRun: true}
	spec, err := imageRequest("example", settings{}, args)
	if err != nil || spec.fields["model"] != "gpt-image-2.6-sunburst" || spec.payload["size"] != "2048x2048" || spec.fields["size"] != "2048x2048" {
		t.Fatal(spec, err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 32, 16))); err != nil {
		t.Fatal(err)
	}
	result := spec.result([][]byte{buf.Bytes(), buf.Bytes()}, []string{"1.png", "2.png"})
	if result["actual_size"] != "32x16" || result["actual_sizes"].([]string)[1] != "32x16" || result["warning"] == nil {
		t.Fatal(result)
	}
	args.model = "Grok"
	args.size = "4K"
	spec, err = imageRequest("example", settings{}, args)
	if err != nil || spec.payload["size"] != "3840x2160" || spec.payload["resolution"] != "2k" || spec.fields["resolution"] != "2k" || spec.note == "" {
		t.Fatal(spec, err)
	}
	args.size = "768×1024"
	spec, err = imageRequest("example", settings{}, args)
	if err != nil || spec.payload["size"] != "768x1024" {
		t.Fatal(spec, err)
	}
	args.size = "3K"
	if _, err = imageRequest("example", settings{}, args); err == nil {
		t.Fatal("invalid size accepted")
	}
}

func mockMediaService(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("CODEX_IMAGE_DEFAULT_MODEL", "")
	t.Setenv("CODEX_VIDEO_DEFAULT_MODEL", "")
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("CODEX_API_URL", server.URL)
	t.Setenv("CODEX_API_KEY", "synthetic-media-only-key")
}

func TestVideoDownloadAndResume(t *testing.T) {
	for _, mode := range []string{"direct", "redirect", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			const sample = "\x00\x00\x00\x18ftypisom1234567890"
			var submits, downloads atomic.Int32
			cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("credential reached CDN")
				}
				downloads.Add(1)
				io.WriteString(w, sample)
			}))
			defer cdn.Close()
			mockMediaService(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer synthetic-media-only-key" {
					t.Error("missing gateway credential")
				}
				switch r.URL.Path {
				case "/v1/videos":
					submits.Add(1)
					var body map[string]string
					if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body["model"] != "grok-imagine-video-1.5" || body["size"] != "1920x1080" || body["seconds"] != "8" {
						t.Errorf("bad submit %v", body)
					}
					io.WriteString(w, `{"data":{"task_id":"vid_001"}}`)
				case "/v1/videos/vid_001":
					fmt.Fprintf(w, `{"data":{"task_status":"completed","video_url":"%s/video"}}`, cdn.URL)
				case "/v1/videos/vid_001/content":
					switch mode {
					case "direct":
						downloads.Add(1)
						io.WriteString(w, sample)
					case "redirect":
						http.Redirect(w, r, cdn.URL+"/clip", 302)
					default:
						w.WriteHeader(404)
					}
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
					w.WriteHeader(400)
				}
			})
			dest := filepath.Join(t.TempDir(), "one.mp4")
			if err := runVideo([]string{"--prompt", "demo", "--size", "4K", "--model", "Grok 视频 1.5", "--out", dest}); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(dest); err != nil || string(data) != sample {
				t.Fatal("wrong content")
			}
			if err := runVideo([]string{"--resume", "vid_001", "--out", dest, "--force"}); err != nil {
				t.Fatal(err)
			}
			if submits.Load() != 1 || downloads.Load() != 2 {
				t.Fatal("unexpected request count")
			}
		})
	}
}
func TestVideoNoDuplicateSubmit(t *testing.T) {
	for _, code := range []int{401, 404, 429, 500, 504, 307, 200} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var count atomic.Int32
			mockMediaService(t, func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				w.Header().Set("Location", "/v1/video/generations")
				w.WriteHeader(code)
				io.WriteString(w, "synthetic-media-only-key")
			})
			err := runVideo([]string{"--prompt", "demo", "--out-dir", t.TempDir()})
			if err == nil || strings.Contains(err.Error(), "synthetic-media-only-key") || count.Load() != 1 {
				t.Fatal("unexpected replay or unredacted error", count.Load())
			}
		})
	}
}
func TestVideoResumeTimeout(t *testing.T) {
	var count atomic.Int32
	mockMediaService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/video/generations/vid123" {
			t.Error("unexpected submit or path")
		}
		count.Add(1)
		io.WriteString(w, `{"status":"processing"}`)
	})
	dest := filepath.Join(t.TempDir(), "out.mp4")
	err := runVideo([]string{"--resume", "vid123", "--timeout", "1", "--route", "video/generations", "--out", dest})
	if err == nil || !strings.Contains(err.Error(), "vid123") || count.Load() != 1 {
		t.Fatal(err)
	}
	if _, err = os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("unexpected partial output")
	}
}
func TestNoImageReplay(t *testing.T) {
	var count atomic.Int32
	mockMediaService(t, func(w http.ResponseWriter, r *http.Request) { count.Add(1); w.WriteHeader(504) })
	_, err := generate("test", "out.png", commonArgs{model: "2.6", size: "1K", n: 1, quality: "auto", outDir: t.TempDir(), maxAttempts: 3, timeout: time.Second})
	if err == nil || count.Load() != 1 {
		t.Fatal("unexpected image replay")
	}
}
