package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStableVersionComparison(t *testing.T) {
	for _, c := range []struct {
		a, b   string
		result bool
	}{
		{"1.10.0", "1.9.9", true}, {"2.0.0", "1.22.0", true}, {"1.1.0", "1.1.0", false}, {"1.0.99", "1.1.0", false},
		{"1.1.1-rc", "1.1.0", false}, {"01.3.5", "1.1.0", false}, {"../bad", "1.1.0", false},
	} {
		if newer(c.a, c.b) != c.result {
			t.Fatal(c)
		}
	}
}

type fakeRelease func(*http.Request) (*http.Response, error)

func (f fakeRelease) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestCheckAndConsent(t *testing.T) {
	ui := testPanel(t, "https://example.invalid")
	old := releaseHTTP
	defer func() { releaseHTTP = old }()
	count := 0
	digest := "sha256:" + strings.Repeat("1", 64)
	releaseHTTP = &http.Client{Transport: fakeRelease(func(r *http.Request) (*http.Response, error) {
		count++
		if r.Method != "GET" || r.URL.String() != latestURL || r.Header.Get("Authorization") != "" {
			t.Fatal("unexpected release request", r.URL)
		}
		body := fmt.Sprintf(`{"tag_name":"v99.0.0","body":"update","assets":[{"name":"codex-image-v99.0.0.zip","digest":%q,"size":4242,"state":"uploaded"}]}`, digest)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	for range 2 {
		got, err := checkRelease(context.Background(), ui.store, true)
		if err != nil || !got.Newer || got.Notes != "update" || got.Digest != digest {
			t.Fatal(got, err)
		}
	}
	if count != 1 {
		t.Fatal("not cached")
	}
	path := "/api/update/apply"
	body := `{"latest":"99.0.0","digest":"untrusted"}`
	if apiRequest(ui, "POST", path, body, ui.token, "https://else.invalid").Code != 403 {
		t.Fatal("foreign origin accepted")
	}
	if apiRequest(ui, "POST", path, body, "wrong", "http://"+ui.host).Code != 401 {
		t.Fatal("wrong token accepted")
	}
	if apiRequest(ui, "POST", path, body, ui.token, "http://"+ui.host).Code != 409 || count != 2 {
		t.Fatal("failed to recheck")
	}
	digest = ""
	info, err := latestRelease(context.Background())
	if err != nil || !info.Newer || info.Digest != "" || !strings.Contains(info.Message, "缺少") {
		t.Fatal("missing asset presented as installable")
	}
}
func makeBundle(v string) map[string][]byte {
	files := map[string][]byte{"SKILL.md": []byte("skill " + v), "agents/openai.yaml": []byte("test"), "src/version.txt": []byte(v), executableName(): []byte("test " + v)}
	manifest := fileList{}
	for name, data := range files {
		manifest[name] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	files["manifest.json"], _ = json.Marshal(manifest)
	return files
}
func zipBundle(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for key, val := range files {
		f, e := zw.Create("skills/codex-image/" + key)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = f.Write(val); e != nil {
			t.Fatal(e)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
func TestArchiveSwitchAndRollback(t *testing.T) {
	const next = "99.0.0"
	for _, mode := range []string{"success", "bad archive", "local edit", "rollback", "traversal", "wrong version"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, "skills", "codex-image")
			for key, data := range makeBundle(version) {
				if err := writeLocal(filepath.Join(root, key), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			extra := filepath.Join(root, "custom.txt")
			if err := os.WriteFile(extra, []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
			fresh := makeBundle(next)
			switch mode {
			case "bad archive":
				fresh["SKILL.md"] = []byte("wrong")
			case "local edit":
				if e := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("mine"), 0600); e != nil {
					t.Fatal(e)
				}
			case "traversal":
				fresh["../escaped"] = []byte("bad")
			case "wrong version":
				fresh = makeBundle("98.0.0")
			}
			backup, err := applyArchive(root, next, zipBundle(t, fresh), func(dir, v string) error {
				if mode == "rollback" && dir == root {
					return errors.New("forced failure")
				}
				return nil
			})
			b, _ := os.ReadFile(extra)
			if string(b) != "preserve" {
				t.Fatal("unmanaged file changed")
			}
			if mode == "success" {
				if err != nil {
					t.Fatal(err)
				}
				if _, e := checkFiles(root, next); e != nil {
					t.Fatal(e)
				}
				if _, e := checkFiles(backup, version); e != nil {
					t.Fatal(e)
				}
				return
			}
			if err == nil {
				t.Fatal("unsafe update succeeded")
			}
			if mode == "rollback" && !strings.Contains(err.Error(), "已恢复") {
				t.Fatal(err)
			}
			if mode == "local edit" {
				data, _ := os.ReadFile(filepath.Join(root, "SKILL.md"))
				if string(data) != "mine" {
					t.Fatal("overwrote local file")
				}
			} else if _, e := checkFiles(root, version); e != nil {
				t.Fatal(e)
			}
		})
	}
}
