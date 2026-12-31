package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var videoID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.:-]{0,255}$`)

func videoField(m map[string]any, names ...string) string {
	data, _ := m["data"].(map[string]any)
	for _, obj := range []map[string]any{m, data} {
		for _, name := range names {
			if val, ok := obj[name].(string); ok && strings.TrimSpace(val) != "" {
				return strings.TrimSpace(val)
			}
		}
	}
	return ""
}

type videoAPI struct {
	cfg    settings
	path   string
	client *http.Client
}

func (api videoAPI) json(ctx context.Context, suffix string, payload map[string]string) (map[string]any, int, error) {
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		method = http.MethodPost
		raw, _ := json.Marshal(payload)
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, api.cfg.APIURL+api.path+suffix, body)
	if err != nil {
		return nil, 0, errors.New("无效的视频接口地址")
	}
	req.Header.Set("Authorization", "Bearer "+api.cfg.APIKey)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := api.client.Do(req)
	if err != nil {
		return nil, 0, errors.New("视频请求连接失败或超时")
	}
	defer resp.Body.Close()
	code := resp.StatusCode
	if code < 200 || code >= 300 {
		return nil, code, fmt.Errorf("视频接口返回 HTTP %d", code)
	}
	var result map[string]any
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&result) != nil {
		return nil, code, errors.New("视频接口返回格式异常")
	}
	return result, code, nil
}

func (api videoAPI) poll(ctx context.Context, id string, interval time.Duration) (map[string]any, error) {
	for {
		job, code, err := api.json(ctx, "/"+id, nil)
		if err != nil && code != 0 && !retryable[code] {
			return nil, err
		}
		if err == nil {
			switch strings.ToLower(videoField(job, "status", "task_status")) {
			case "completed", "success", "succeed", "succeeded", "done":
				return job, nil
			case "failed", "failure", "fail", "cancelled", "canceled", "expired":
				return nil, errors.New("视频任务失败、已取消或过期")
			case "":
				if videoField(job, "url", "result_url", "video_url") != "" {
					return job, nil
				}
				return nil, errors.New("没有收到视频任务状态")
			}
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("等待视频超时，可使用 --resume 继续查询")
		case <-time.After(interval):
		}
	}
}

func validMediaURL(u *url.URL) bool {
	if u == nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())
}

// Only the configured content endpoint receives credentials. Redirects and
// provider-returned links are fetched as anonymous downloads, even on subdomains.
func (api videoAPI) download(ctx context.Context, source, dest string, authenticated, force bool) error {
	req, err := http.NewRequestWithContext(ctx, "GET", source, nil)
	if err != nil || !validMediaURL(req.URL) {
		return errors.New("视频下载地址不受支持")
	}
	if authenticated {
		req.Header.Set("Authorization", "Bearer "+api.cfg.APIKey)
	}
	client := *api.client
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		r.Header.Del("Authorization")
		if len(via) >= 5 || !validMediaURL(r.URL) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("无法连接视频下载地址")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("下载视频返回 HTTP %d", resp.StatusCode)
	}
	stream := bufio.NewReader(resp.Body)
	head, _ := stream.Peek(12)
	if len(head) < 12 || string(head[4:8]) != "ftyp" {
		return errors.New("下载结果不是可识别的 MP4 视频")
	}
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".video-*.part")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = io.Copy(temp, stream)
	closeErr := temp.Close()
	if err != nil || closeErr != nil {
		return errors.New("视频未完整写入，可使用 --resume 重试下载")
	}
	if err = checkOutputs([]string{dest}, force); err != nil {
		return err
	}
	return os.Rename(temp.Name(), dest)
}

func (api videoAPI) finish(ctx context.Context, id, dest string, force bool) error {
	job, err := api.poll(ctx, id, 5*time.Second)
	if err != nil {
		return err
	}
	err = api.download(ctx, api.cfg.APIURL+api.path+"/"+id+"/content", dest, true, force)
	if err != nil {
		if source := videoField(job, "url", "result_url", "video_url"); source != "" {
			return api.download(ctx, source, dest, false, force)
		}
	}
	return err
}

func runVideo(argv []string) error {
	fs := flag.NewFlagSet("video", flag.ContinueOnError)
	prompt := fs.String("prompt", "", "text prompt")
	file := fs.String("prompt-file", "", "UTF-8 prompt file")
	model := fs.String("model", "", "video model or alias")
	size := fs.String("size", "1K", "1K, 2K, 4K (1080p), 480p, 720p, 1080p or WIDTHxHEIGHT")
	seconds := fs.Int("seconds", 8, "duration in seconds")
	timeout := fs.Int("timeout", 600, "total timeout in seconds")
	resume := fs.String("resume", "", "existing task ID (no submission)")
	route := fs.String("route", "videos", "videos or video/generations")
	out := fs.String("out", "", "output MP4 path")
	outDir := fs.String("out-dir", "output/videogen", "default output folder")
	dry := fs.Bool("dry-run", false, "preview without network access")
	force := fs.Bool("force", false, "overwrite existing file")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if fs.NArg() != 0 || *seconds < 1 || *timeout < 1 {
		return errors.New("请检查参数，时长和超时必须为正整数")
	}
	if *route != "videos" && *route != "video/generations" {
		return errors.New("--route 仅支持 videos 或 video/generations")
	}
	id := *resume
	result := map[string]any{"route": *route}
	var payload map[string]string
	seed := id
	if id == "" {
		text, err := promptValue(*prompt, *file)
		if err != nil {
			return err
		}
		name, err := resolveVideoModel(*model)
		if err != nil {
			return err
		}
		pixels, band, note, err := resolveVideoSize(*size)
		if err != nil {
			return err
		}
		payload = map[string]string{"model": name, "prompt": text, "size": pixels, "seconds": strconv.Itoa(*seconds)}
		result["model"], result["size"], result["resolved_size"], result["seconds"] = name, band, pixels, *seconds
		if note != "" {
			result["note"] = note
		}
		seed = text
	} else {
		if !videoID.MatchString(id) || *prompt != "" || *file != "" {
			return errors.New("--resume 需要有效的任务编号，不能同时提交提示词")
		}
		result["task_id"] = id
	}
	if *out == "" {
		sum := sha256.Sum256([]byte(seed))
		*out = fmt.Sprintf("video-%x.mp4", sum[:6])
	}
	if filepath.Dir(*out) == "." {
		*out = filepath.Join(*outDir, *out)
	}
	if filepath.Ext(*out) == "" {
		*out += ".mp4"
	}
	if !strings.EqualFold(filepath.Ext(*out), ".mp4") {
		return errors.New("请使用 .mp4 输出路径")
	}
	dest, err := filepath.Abs(*out)
	if err != nil {
		return err
	}
	if err = checkOutputs([]string{dest}, *force); err != nil {
		return err
	}
	result["outputs"] = []string{dest}
	if *dry {
		result["dry_run"] = true
		if payload != nil {
			result["payload"] = payload
		}
		printJSON(result)
		return nil
	}
	cfg, err := resolveSettings(true)
	if err != nil {
		return err
	}
	if cfg.Source == "codex" {
		return errors.New("视频仅支持 API 服务，请在配置页切换后重试")
	}
	api := videoAPI{cfg, "/" + *route, diagnosticClient(120 * time.Second)}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeout)*time.Second)
	defer cancel()
	if payload != nil {
		// Never replay a billable request, including when the response is lost.
		job, _, err := api.json(ctx, "", payload)
		if err != nil {
			return fmt.Errorf("%w，未自动重提。请先在服务商处核对任务记录", err)
		}
		id = videoField(job, "id", "task_id", "request_id")
		if !videoID.MatchString(id) || strings.Contains(id, cfg.APIKey) {
			return errors.New("未收到有效任务编号，请先核对服务商记录，避免重复提交")
		}
		result["task_id"] = id
		fmt.Fprintf(os.Stderr, "视频已提交。继续查询可用 video --resume %s --route %s\n", id, *route)
	}
	if err := api.finish(ctx, id, dest, *force); err != nil {
		return fmt.Errorf("任务 %s（--route %s）: %w", id, *route, err)
	}
	result["status"] = "completed"
	printJSON(result)
	return nil
}
