package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"

	"strings"
	"sync"
	"time"
)

const (
	defaultModel   = "gpt-image-2"
	preferredModel = "gpt-image-2.5"
	defaultSize    = "1024x1024"
	defaultQuality = "auto"
	defaultOutDir  = "output/imagegen"
)

var retryable = map[int]bool{429: true, 500: true, 502: true, 503: true, 504: true, 524: true}

type commonArgs struct {
	ratio, modelPreference string
	channel                string
	transparent            bool
	panelConfig            *settings
	modelSelector          *imageModelSelector
	model                  string
	size                   string
	quality                string
	n                      int
	outDir                 string
	force                  bool
	dryRun                 bool
	maxAttempts            int
	timeout                time.Duration
}

type apiResponse struct {
	Data []struct {
		B64JSON string `json:"b64_json"`
		URL     string `json:"url"`
	} `json:"data"`
}

type batchJob struct {
	Prompt  string `json:"prompt"`
	Model   string `json:"model,omitempty"`
	Size    string `json:"size,omitempty"`
	Quality string `json:"quality,omitempty"`
	N       int    `json:"n,omitempty"`
	Out     string `json:"out,omitempty"`
}

func endpoint(base, operation string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base + "/images/" + operation
}

func validateQuality(model, q string) error {
	switch q {
	case "auto", "low", "medium", "high":
		return nil
	case "xhigh", "max":
		if model == "auto" || premiumModel.MatchString(model) {
			return nil
		}
		return errors.New("超高和极致仅适用于 GPT Image 2.5 / 2.6 系列，请改选模型或画质")
	default:
		return errors.New("quality must be auto, low, medium, high, xhigh, or max")
	}
}

func validateCommon(args commonArgs) error {
	if args.n < 1 || args.n > 10 {
		return errors.New("n must be from 1 to 10")
	}
	if args.maxAttempts < 1 {
		return errors.New("--max-attempts must be at least 1")
	}
	if args.timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	model, err := resolveModel(args.model)
	if err != nil {
		return err
	}
	if err = validateQuality(model, args.quality); err != nil {
		return err
	}
	_, err = resolveSize(args.size)
	return err
}

func promptValue(prompt, promptFile string) (string, error) {
	if (prompt == "") == (promptFile == "") {
		return "", errors.New("provide exactly one of --prompt or --prompt-file")
	}
	if promptFile != "" {
		data, err := os.ReadFile(promptFile)
		if err != nil {
			return "", fmt.Errorf("could not read prompt file: %w", err)
		}
		prompt = string(data)
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return "", errors.New("prompt must not be empty")
	}
	return prompt, nil
}

func outputPaths(out, outDir, prompt string, n int) []string {
	if out == "" {
		sum := sha256.Sum256([]byte(prompt))
		out = "image-" + hex.EncodeToString(sum[:6]) + ".png"
	}
	if filepath.Dir(out) == "." {
		out = filepath.Join(outDir, out)
	}
	ext := filepath.Ext(out)
	if ext == "" {
		ext = ".png"
		out += ext
	}
	if n == 1 {
		return []string{out}
	}
	base := strings.TrimSuffix(out, ext)
	paths := make([]string, n)
	for i := range paths {
		paths[i] = fmt.Sprintf("%s-%d%s", base, i+1, ext)
	}
	return paths
}

func checkOutputs(paths []string, force bool) error {
	if force {
		return nil
	}
	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("refusing to overwrite existing file: %s", path)
		}
	}
	return nil
}

func doRequest(client *http.Client, makeRequest func() (*http.Request, error), maxAttempts int, prompt string) ([]byte, error) {
	var last string
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		req, err := makeRequest()
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err == nil {
			ok := resp.StatusCode >= 200 && resp.StatusCode < 300
			var reader io.Reader = resp.Body
			if !ok {
				reader = io.LimitReader(resp.Body, 64<<10)
			}
			body, readErr := io.ReadAll(reader)
			resp.Body.Close()
			if ok {
				if readErr != nil {
					return nil, errors.New("could not read API response")
				}
				return body, nil
			}
			key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
			last = imageHTTPError(resp.StatusCode, body, key, prompt)
			if (req.Method == http.MethodPost && resp.StatusCode != 429) || !retryable[resp.StatusCode] || attempt == maxAttempts {
				return nil, errors.New(last)
			}
		} else {
			last = "API request failed: network error or timeout"
			if req.Method == http.MethodPost || attempt == maxAttempts {
				return nil, errors.New(last)
			}
		}
		time.Sleep(time.Duration(750*(1<<(attempt-1))) * time.Millisecond)
	}
	return nil, errors.New(last)
}

func decodeResponse(raw []byte, client *http.Client) ([][]byte, error) {
	var result apiResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, errors.New("API returned invalid JSON")
	}
	if len(result.Data) == 0 {
		return nil, errors.New("API response contains no image data")
	}
	images := make([][]byte, 0, len(result.Data))
	for _, item := range result.Data {
		if item.B64JSON != "" {
			data, err := base64.StdEncoding.DecodeString(item.B64JSON)
			if err != nil {
				return nil, errors.New("API returned invalid base64 image data")
			}
			images = append(images, data)
		} else if item.URL != "" {
			if _, err := url.ParseRequestURI(item.URL); err != nil {
				return nil, errors.New("API returned an invalid image URL")
			}
			resp, err := client.Get(item.URL)
			if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
				if resp != nil {
					resp.Body.Close()
				}
				return nil, errors.New("could not download image URL")
			}
			data, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				return nil, errors.New("could not read downloaded image")
			}
			images = append(images, data)
		} else {
			return nil, errors.New("API image entry contains neither b64_json nor url")
		}
	}
	return images, nil
}

func saveImages(images [][]byte, paths []string) ([]string, error) {
	if len(images) != len(paths) {
		return nil, fmt.Errorf("API returned %d image(s), expected %d", len(images), len(paths))
	}
	abs := make([]string, len(paths))
	for i, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return nil, fmt.Errorf("could not create output directory: %w", err)
		}
		if err := os.WriteFile(path, images[i], 0644); err != nil {
			return nil, fmt.Errorf("could not write output: %w", err)
		}
		abs[i], _ = filepath.Abs(path)
	}
	return abs, nil
}

func (args commonArgs) settings() (settings, error) {
	if args.panelConfig != nil {
		return *args.panelConfig, nil
	}
	cfg, err := resolveSettings(!args.dryRun)
	if err == nil && args.channel != "" && (args.channel == "codex") != (cfg.Source == "codex") {
		return settings{}, errors.New("图片服务已切换，请核对通道后重新提交")
	}
	return cfg, err
}

func generate(prompt, out string, args commonArgs) (map[string]any, error) {
	if err := validateCommon(args); err != nil {
		return nil, err
	}
	paths := outputPaths(out, args.outDir, prompt, args.n)
	if err := checkOutputs(paths, args.force); err != nil {
		return nil, err
	}
	config, err := args.settings()
	if err != nil {
		return nil, err
	}
	if config.Source == "codex" {
		return codexImages(prompt, nil, "", paths, args)
	}
	ep := endpoint(config.APIURL, "generations")
	requestedModel := args.model
	spec, err := imageRequest(prompt, config, args)
	if err != nil {
		return nil, err
	}
	payload := spec.payload
	if args.dryRun {
		return map[string]any{"dry_run": true, "endpoint": ep, "payload": payload, "outputs": paths, "model_selection": requestedModel}, nil
	}
	key := config.APIKey
	body, _ := json.Marshal(payload)
	client := diagnosticClient(args.timeout)
	raw, err := doRequest(client, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, ep, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Content-Type", "application/json")
		}
		return req, err
	}, args.maxAttempts, prompt)
	if err != nil {
		return nil, err
	}
	images, err := decodeResponse(raw, &http.Client{Timeout: args.timeout})
	if err != nil {
		return nil, err
	}
	outputs, err := saveImages(images, paths)
	if err != nil {
		return nil, err
	}
	return spec.result(images, outputs), nil
}

var imageExtensions = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp"}

// CreateFormFile uses application/octet-stream, which some gateways copy
// verbatim into the data URL. Sniff the bytes and send them unchanged.
func writeImagePart(w *multipart.Writer, field, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	head, err := reader.Peek(512)
	if err != nil && err != io.EOF {
		return err
	}
	kind := http.DetectContentType(head)
	if !strings.HasPrefix(kind, "image/") {
		return errors.New("无法识别图片格式，请检查文件内容")
	}
	name := filepath.Base(path)
	if ext := imageExtensions[kind]; ext != "" {
		name = strings.TrimSuffix(name, filepath.Ext(name)) + ext
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": field, "filename": name}))
	header.Set("Content-Type", kind)
	part, err := w.CreatePart(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(part, reader)
	return err
}

func edit(prompt string, imagePaths []string, mask, out string, args commonArgs) (map[string]any, error) {
	if err := validateCommon(args); err != nil {
		return nil, err
	}
	for _, path := range append(append([]string{}, imagePaths...), mask) {
		if path == "" {
			continue
		}
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			return nil, fmt.Errorf("input file not found: %s", path)
		}
	}
	paths := outputPaths(out, args.outDir, prompt, args.n)
	if err := checkOutputs(paths, args.force); err != nil {
		return nil, err
	}
	config, err := args.settings()
	if err != nil {
		return nil, err
	}
	if config.Source == "codex" {
		return codexImages(prompt, imagePaths, mask, paths, args)
	}
	ep := endpoint(config.APIURL, "edits")
	requestedModel := args.model
	spec, err := imageRequest(prompt, config, args)
	if err != nil {
		return nil, err
	}
	fields := spec.fields
	if args.dryRun {
		return map[string]any{"dry_run": true, "endpoint": ep, "fields": fields, "images": imagePaths, "mask": mask, "outputs": paths, "model_selection": requestedModel}, nil
	}
	key := config.APIKey
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for name, value := range fields {
		_ = writer.WriteField(name, value)
	}
	for i, path := range imagePaths {
		if err := writeImagePart(writer, "image", path); err != nil {
			return nil, fmt.Errorf("第 %d 张参考图读取失败，%w", i+1, err)
		}
	}
	if mask != "" {
		if err := writeImagePart(writer, "mask", mask); err != nil {
			return nil, fmt.Errorf("蒙版读取失败，%w", err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	contentType := writer.FormDataContentType()
	data := body.Bytes()
	client := diagnosticClient(args.timeout)
	raw, err := doRequest(client, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, ep, bytes.NewReader(data))
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Content-Type", contentType)
		}
		return req, err
	}, args.maxAttempts, prompt)
	if err != nil {
		return nil, err
	}
	images, err := decodeResponse(raw, &http.Client{Timeout: args.timeout})
	if err != nil {
		return nil, err
	}
	outputs, err := saveImages(images, paths)
	if err != nil {
		return nil, err
	}
	return spec.result(images, outputs), nil
}

func printJSON(value any) {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
}

func parseCommon(fs *flag.FlagSet, argv []string, args *commonArgs) error {
	var timeout float64
	store, _ := defaultConfigStore()
	model := chatModel(store)
	defaultTimeout := 150.0
	if store != nil {
		channel, err := store.channel()
		if err != nil {
			return err
		}
		args.channel = channel
		if channel == "codex" {
			model = "auto"
			defaultTimeout = 480
		}
	}
	if args.channel == "codex" {
		fs.StringVar(&args.ratio, "ratio", "auto", "preferred canvas ratio, e.g. 9:16 (Codex only)")
		fs.StringVar(&args.modelPreference, "model-preference", "auto", "optional model name in the prompt, not an API selector")
	}
	fs.StringVar(&args.model, "model", model, "saved panel model, auto (prefers 2.6 Flare), or an exact model")
	args.modelSelector = &imageModelSelector{}
	fs.StringVar(&args.size, "size", "auto", "1K, 2K, 4K, auto or WIDTHxHEIGHT")
	fs.StringVar(&args.quality, "quality", defaultQuality, "auto, low, medium, high, xhigh, or max")
	fs.BoolVar(&args.transparent, "transparent", false, "request a transparent PNG and verify output transparency")
	fs.IntVar(&args.n, "n", 1, "number of variants (1-10)")
	fs.StringVar(&args.outDir, "out-dir", defaultOutDir, "default output directory")
	fs.BoolVar(&args.force, "force", false, "overwrite existing outputs")
	fs.BoolVar(&args.dryRun, "dry-run", false, "validate without network access")
	fs.IntVar(&args.maxAttempts, "max-attempts", 3, "maximum attempts on rate limit (HTTP 429)")
	fs.Float64Var(&timeout, "timeout", defaultTimeout, "request timeout in seconds")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected positional arguments; quote model names and prompts containing spaces")
	}
	args.timeout = time.Duration(timeout * float64(time.Second))
	return nil
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func runGenerate(argv []string) error {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	var prompt, promptFile, out string
	fs.StringVar(&prompt, "prompt", "", "prompt text")
	fs.StringVar(&promptFile, "prompt-file", "", "UTF-8 prompt file")
	fs.StringVar(&out, "out", "", "output path")
	var args commonArgs
	if err := parseCommon(fs, argv, &args); err != nil {
		return err
	}
	finalPrompt, err := promptValue(prompt, promptFile)
	if err != nil {
		return err
	}
	result, err := generate(finalPrompt, out, args)
	if err == nil {
		printJSON(result)
	}
	return err
}

func runEdit(argv []string) error {
	fs := flag.NewFlagSet("edit", flag.ContinueOnError)
	var images stringList
	var prompt, promptFile, mask, out string
	fs.Var(&images, "image", "input image; repeat for multiple images")
	fs.StringVar(&mask, "mask", "", "optional PNG mask")
	fs.StringVar(&prompt, "prompt", "", "prompt text")
	fs.StringVar(&promptFile, "prompt-file", "", "UTF-8 prompt file")
	fs.StringVar(&out, "out", "", "output path")
	var args commonArgs
	if err := parseCommon(fs, argv, &args); err != nil {
		return err
	}
	if len(images) == 0 {
		return errors.New("provide at least one --image")
	}
	finalPrompt, err := promptValue(prompt, promptFile)
	if err != nil {
		return err
	}
	result, err := edit(finalPrompt, images, mask, out, args)
	if err == nil {
		printJSON(result)
	}
	return err
}

func runBatch(argv []string) error {
	fs := flag.NewFlagSet("generate-batch", flag.ContinueOnError)
	var input string
	var concurrency int
	var failFast bool
	fs.StringVar(&input, "input", "", "JSONL input path")
	fs.IntVar(&concurrency, "concurrency", 2, "parallel jobs")
	fs.BoolVar(&failFast, "fail-fast", false, "stop scheduling after a failure")
	var args commonArgs
	if err := parseCommon(fs, argv, &args); err != nil {
		return err
	}
	if input == "" || concurrency < 1 {
		return errors.New("--input is required and --concurrency must be at least 1")
	}
	if args.channel == "codex" {
		concurrency = 1
		failFast = true
	}
	file, err := os.Open(input)
	if err != nil {
		return fmt.Errorf("could not read batch input: %w", err)
	}
	defer file.Close()
	var jobs []batchJob
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var job batchJob
		if err := json.Unmarshal(scanner.Bytes(), &job); err != nil || strings.TrimSpace(job.Prompt) == "" {
			return errors.New("each JSONL line must contain a non-empty prompt")
		}
		jobs = append(jobs, job)
	}
	if err := scanner.Err(); err != nil || len(jobs) == 0 {
		return errors.New("batch input contains no valid jobs")
	}
	type result struct {
		Index int            `json:"index"`
		OK    bool           `json:"ok"`
		Data  map[string]any `json:"data,omitempty"`
		Error string         `json:"error,omitempty"`
	}
	results := make([]result, len(jobs))
	queue := make(chan int)
	var wg sync.WaitGroup
	var failed bool
	var mu sync.Mutex
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range queue {
				mu.Lock()
				stop := failFast && failed
				mu.Unlock()
				if stop {
					continue
				}
				job := jobs[index]
				jobArgs := args
				if job.Model != "" {
					jobArgs.model = job.Model
				}
				if job.Size != "" {
					jobArgs.size = job.Size
				}
				if job.Quality != "" {
					jobArgs.quality = job.Quality
				}
				if job.N != 0 {
					jobArgs.n = job.N
				}
				data, err := generate(strings.TrimSpace(job.Prompt), job.Out, jobArgs)
				if data["partial"] == true {
					err = errors.New("仅部分图片已保存，请检查 warning 和已输出文件")
				}
				results[index] = result{Index: index + 1, OK: err == nil, Data: data}
				if err != nil {
					results[index].Error = err.Error()
					mu.Lock()
					failed = true
					mu.Unlock()
				}
			}
		}()
	}
	for index := range jobs {
		mu.Lock()
		stop := failFast && failed
		mu.Unlock()
		if stop {
			break
		}
		queue <- index
	}
	close(queue)
	wg.Wait()
	succeeded, failures := 0, 0
	for _, item := range results {
		if item.Index == 0 {
			continue
		}
		if item.OK {
			succeeded++
		} else {
			failures++
		}
	}
	printJSON(map[string]any{"jobs": results, "succeeded": succeeded, "failed": failures})
	if failures > 0 {
		return errors.New("one or more batch jobs failed")
	}
	return nil
}

func usage() {
	fmt.Fprintln(os.Stderr, "Usage: codex-image <version|update|configure|status|panel|models|generate|generate-batch|edit|video> [options]")
	fmt.Fprintln(os.Stderr, "configure: 打开本地中文配置页；status [--check]: 查看配置状态或检测账号连接（不显示密钥）")
}

func main() {
	if len(os.Args) < 2 {
		os.Args = append(os.Args, "configure")
	}
	var err error
	switch os.Args[1] {
	case "version", "--version":
		fmt.Println("v" + version)
	case "update":
		err = runUpdate(os.Args[2:])
	case "configure":
		err = runConfigure(os.Args[2:])
	case "status":
		err = runStatus(os.Args[2:])
	case "_configure-server":
		err = serveConfiguration()
	case "panel":
		err = runPanel(os.Args[2:])
	case "_panel-server":
		err = servePanel()
	case "models":
		err = runModels(os.Args[2:])
	case "video":
		err = runVideo(os.Args[2:])
	case "generate":
		err = runGenerate(os.Args[2:])
	case "generate-batch":
		err = runBatch(os.Args[2:])
	case "edit":
		err = runEdit(os.Args[2:])
	case "--help", "-h", "help":
		usage()
		return
	default:
		err = fmt.Errorf("unknown command: %s", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}
}
