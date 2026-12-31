package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed version.txt
var embeddedVersion string

//go:embed changes.md
var changes string

//go:embed update.html
var updateHTML string

var version = strings.TrimSpace(embeddedVersion)

const repository = "IGreyeyes/codex-image"
const latestURL = "https://api.github.com/repos/" + repository + "/releases/latest"
const archiveLimit = 128 << 20

var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
var digestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

type releaseInfo struct {
	Current    string    `json:"current"`
	Latest     string    `json:"latest,omitempty"`
	Notes      string    `json:"notes,omitempty"`
	LocalNotes string    `json:"local_notes"`
	Newer      bool      `json:"newer"`
	Digest     string    `json:"digest,omitempty"`
	Message    string    `json:"message"`
	Checked    time.Time `json:"checked"`
	Backup     string    `json:"backup,omitempty"`
}

var localBetaRE = regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+)-beta\.[1-9][0-9]*$`)

func newer(candidate, current string) bool {
	stable := current
	if match := localBetaRE.FindStringSubmatch(current); match != nil {
		stable = match[1]
	}
	if !versionRE.MatchString(candidate) || !versionRE.MatchString(stable) {
		return false
	}
	parse := func(v string) []int {
		var parts []int
		for _, s := range strings.Split(v, ".") {
			n, _ := strconv.Atoi(s)
			parts = append(parts, n)
		}
		return parts
	}
	return (current != stable && candidate == stable) || slices.Compare(parse(candidate), parse(stable)) > 0
}

// GitHub requests must never inherit the configured image service's key or URL.
var releaseHTTP = &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
	host := req.URL.Hostname()
	if len(via) > 4 || req.URL.Scheme != "https" || !(host == "github.com" || host == "api.github.com" || strings.HasSuffix(host, ".githubusercontent.com")) {
		return errors.New("unexpected release redirect")
	}
	return nil
}}

func githubGet(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "codex-image/"+version)
	resp, err := releaseHTTP.Do(req)
	if err != nil {
		return nil, errors.New("无法连接 GitHub，请检查网络或稍后重试")
	}
	return resp, nil
}

func latestRelease(ctx context.Context) (releaseInfo, error) {
	info := releaseInfo{Current: version, LocalNotes: changes, Checked: time.Now()}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	resp, err := githubGet(ctx, latestURL)
	if err != nil {
		return info, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 404:
		info.Message = "GitHub 暂无可读取的正式发行版。普通代码提交不会触发更新。"
		return info, nil
	case 403, 429:
		return info, errors.New("GitHub 拒绝访问或请求次数已达上限，请稍后重试")
	case 200:
	default:
		return info, fmt.Errorf("检查更新失败（GitHub HTTP %d）", resp.StatusCode)
	}
	var release struct {
		Tag               string `json:"tag_name"`
		Body              string
		Prerelease, Draft bool
		Assets            []struct {
			Name, Digest, State string
			Size                int64
		}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&release) != nil || release.Draft || release.Prerelease || !strings.HasPrefix(release.Tag, "v") || !versionRE.MatchString(release.Tag[1:]) {
		return info, errors.New("未找到符合 v主版本.次版本.修订号 格式的正式版")
	}
	info.Latest = release.Tag[1:]
	info.Notes = release.Body
	info.Newer = newer(info.Latest, version)
	if !info.Newer {
		info.Message = "当前已是最新正式版。"
		if info.Latest != version {
			info.Message = "当前版本高于 GitHub 最新正式版，已保留当前版本。"
		}
		return info, nil
	}
	name := "codex-image-" + release.Tag + ".zip"
	info.Message = "发现新版，但缺少已上传且具有 SHA-256 校验值的 " + name + "。"
	for _, a := range release.Assets {
		if a.Name == name && a.State == "uploaded" && a.Size > 0 && a.Size <= archiveLimit && digestRE.MatchString(a.Digest) {
			info.Digest = a.Digest
			info.Message = "发现新版本 " + release.Tag + "。更新会保留服务配置、模板和调用偏好。"
			break
		}
	}
	return info, nil
}

func checkRelease(ctx context.Context, store *configStore, useCache bool) (releaseInfo, error) {
	path := filepath.Join(filepath.Dir(store.path), "release-check.json")
	if useCache {
		var cached releaseInfo
		data, err := os.ReadFile(path)
		if err == nil && json.Unmarshal(data, &cached) == nil && cached.Current == version && time.Since(cached.Checked) >= 0 && time.Since(cached.Checked) < 24*time.Hour {
			return cached, nil
		}
	}
	info, err := latestRelease(ctx)
	if err == nil {
		data, _ := json.Marshal(info)
		_ = writeLocal(path, data, 0600)
	}
	return info, err
}

func installRelease(ctx context.Context, info releaseInfo) (string, error) {
	if !newer(info.Latest, version) || !digestRE.MatchString(info.Digest) {
		return "", errors.New("没有可安装的较新正式版")
	}
	root, err := installedRoot()
	if err != nil {
		return "", err
	}
	// Only the version is interpolated. Remote notes and asset URLs are untrusted.
	tag := "v" + info.Latest
	url := "https://github.com/" + repository + "/releases/download/" + tag + "/codex-image-" + tag + ".zip"
	resp, err := githubGet(ctx, url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("安装包下载失败（GitHub HTTP %d）", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, archiveLimit+1))
	if err != nil || len(data) > archiveLimit || fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != info.Digest {
		return "", errors.New("下载未完成或 SHA-256 校验失败，未替换本机文件")
	}
	return applyArchive(root, info.Latest, data, verifyProgram)
}

func runUpdate(argv []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	apply := fs.Bool("apply", false, "install the latest verified stable release")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("请使用 update 或 update --apply")
	}
	store, err := defaultConfigStore()
	if err != nil {
		return err
	}
	ctx := context.Background()
	info, err := checkRelease(ctx, store, false)
	if err != nil {
		return err
	}
	if *apply && info.Newer {
		if info.Digest == "" {
			return errors.New(info.Message)
		}
		info.Backup, err = installRelease(ctx, info)
		if err != nil {
			return err
		}
		info.Message = "已更新到 v" + info.Latest + "，请重新打开面板并在新对话中使用。"
	}
	printJSON(info)
	return nil
}

func (s *configurationServer) serveUpdate(w http.ResponseWriter, r *http.Request) {
	apply := r.URL.Path == "/api/update/apply"
	var choice struct{ Latest, Digest string }
	if apply {
		if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&choice) != nil || choice.Digest == "" {
			panelError(w, 400, "请先检查更新")
			return
		}
		s.mu.Lock()
		if s.panel.busy || s.panel.updating {
			s.mu.Unlock()
			panelError(w, 409, "面板正在处理任务，请稍后再更新")
			return
		}
		s.panel.updating = true
		s.mu.Unlock()
		defer func() { s.mu.Lock(); s.panel.updating = false; s.mu.Unlock() }()
	}
	info, err := checkRelease(r.Context(), s.store, r.Method == http.MethodGet)
	if err != nil {
		if apply {
			panelError(w, 502, err.Error())
			return
		}
		info.Message = err.Error()
	}
	if apply {
		// Re-read GitHub instead of trusting the cached or browser-provided digest.
		if !info.Newer || choice.Latest != info.Latest || choice.Digest != info.Digest {
			panelError(w, 409, "发布信息已变化，请重新检查更新")
			return
		}
		info.Backup, err = installRelease(r.Context(), info)
		if err != nil {
			panelError(w, 409, err.Error())
			return
		}
		info.Message = "已安装 v" + info.Latest + "。当前窗口仍在使用旧版，请关闭并重新打开面板，在 Codex 新对话中使用新版。"
	}
	writeConfigJSON(w, 200, info)
}
