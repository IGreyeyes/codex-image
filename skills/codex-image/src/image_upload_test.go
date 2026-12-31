package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEditImageAndMaskContentTypes(t *testing.T) {
	pic := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	var jpg, mask bytes.Buffer
	if err := jpeg.Encode(&jpg, pic, nil); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&mask, pic); err != nil {
		t.Fatal(err)
	}
	webp, err := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA")
	if err != nil {
		t.Fatal(err)
	}
	files := []struct {
		field, path, mime, ext string
		data                   []byte
	}{
		{"image", "参考图.png", "image/jpeg", ".jpg", jpg.Bytes()},
		{"image", "second.bin", "image/png", ".png", mask.Bytes()},
		{"image", "third", "image/webp", ".webp", webp},
		{"mask", "mask.jpg", "image/png", ".png", mask.Bytes()},
	}
	dir := t.TempDir()
	var paths []string
	for _, f := range files {
		path := filepath.Join(dir, f.path)
		if err := os.WriteFile(path, f.data, 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	var calls atomic.Int32
	mockMediaService(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/images/edits" || r.ParseMultipartForm(1<<20) != nil {
			t.Error("expected a multipart edit")
			return
		}
		defer r.MultipartForm.RemoveAll()
		if r.FormValue("model") != "gpt-image-2.6-sunburst" || r.FormValue("quality") != "max" || r.FormValue("prompt") != "fixture" {
			t.Error("edit arguments changed")
		}
		inputs := append(r.MultipartForm.File["image"], r.MultipartForm.File["mask"]...)
		if len(inputs) != len(files) || len(r.MultipartForm.File["image"]) != 3 {
			t.Errorf("wrong file count %d", len(inputs))
			return
		}
		for i, h := range inputs {
			want := files[i]
			if h.Header.Get("Content-Type") != want.mime || filepath.Ext(h.Filename) != want.ext {
				t.Errorf("%s %d: %s %s", want.field, i, h.Filename, h.Header.Get("Content-Type"))
			}
			f, err := h.Open()
			if err != nil {
				t.Error(err)
				return
			}
			data, err := io.ReadAll(f)
			f.Close()
			if err != nil || !bytes.Equal(data, want.data) {
				t.Errorf("bytes changed for %s", want.path)
			}
		}
		fmt.Fprintf(w, `{"data":[{"b64_json":"%s"}]}`, base64.StdEncoding.EncodeToString(mask.Bytes()))
	})
	args := commonArgs{model: "2.6 日耀", size: "auto", quality: "max", n: 1, outDir: dir, maxAttempts: 3, timeout: 3 * time.Second}
	if _, err = edit("fixture", paths[:3], paths[3], "out.png", args); err != nil || calls.Load() != 1 {
		t.Fatalf("edit failed: %v, calls=%d", err, calls.Load())
	}
}

func TestEditRejectsNonImageBeforePosting(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "wrong.png")
	if err := os.WriteFile(bad, []byte("not image content"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	mockMediaService(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	args := commonArgs{model: "2.6 日耀", size: "auto", quality: "max", n: 1, outDir: dir, maxAttempts: 1, timeout: time.Second}
	_, err := edit("fixture", []string{bad}, "", "out.png", args)
	if err == nil || !strings.Contains(err.Error(), "参考图") || calls.Load() != 0 {
		t.Fatal(err, calls.Load())
	}
}

func TestImageServiceErrorDetails(t *testing.T) {
	const prompt = "private draft"
	var calls atomic.Int32
	mockMediaService(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
			"code": "invalid_image", "param": "images[0].image_url",
			"message": "Unsupported MIME type 'application/octet-stream'\n" + prompt + " synthetic-media-only-key data:image/png;base64,AAAA https://example.invalid/?secret=true Bearer token-value",
			"request": "never_echo",
		}})
	})
	_, err := generate(prompt, "output.png", commonArgs{model: "2.6", size: "auto", quality: "high", n: 1, outDir: t.TempDir(), maxAttempts: 3, timeout: time.Second})
	if err == nil || calls.Load() != 1 {
		t.Fatal("unexpected success or repeat request")
	}
	for _, want := range []string{"HTTP 400", "invalid_image", "images[0].image_url", "application/octet-stream"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, secret := range []string{prompt, "synthetic-media-only-key", "AAAA", "secret", "token-value", "never_echo", "\n"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("unredacted value: %s", secret)
		}
	}
}

func TestImageErrorFormats(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"error":"unsupported quality"}`, "unsupported quality"},
		{`{"message":"bad request"}`, "bad request"},
		{`{"detail":"size too large"}`, "size too large"},
		{`{"error":{"message":"missing mask","code":400}}`, "missing mask"},
		{`{"error":{"type":"invalid_request_error"}}`, "invalid_request_error"},
		{`{"error":{"message":"bad sk-my-private-value"}}`, "bad [已隐藏]"},
		{`<html>secret</html>`, ""},
		{`{"error":{"request":"private"}}`, ""},
	} {
		want := "图片服务返回 HTTP 400"
		if tc.want != "" {
			want += "，" + tc.want
		}
		if got := imageHTTPError(400, []byte(tc.body), "", ""); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
