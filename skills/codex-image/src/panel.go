package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed panel.html
var panelHTML string

// The panel and account CLI share the same pixel targets for standard ratios.
var panelPresets = map[string]map[string]string{
	"1K": {"1:1": "1024x1024", "2:3": "1024x1536", "3:2": "1536x1024", "4:3": "1152x864", "3:4": "864x1152", "16:9": "1280x720", "9:16": "720x1280", "21:9": "1568x672", "9:21": "672x1568"},
	"2K": {"1:1": "2048x2048", "2:3": "1344x2016", "3:2": "2016x1344", "4:3": "2048x1536", "3:4": "1536x2048", "16:9": "2048x1152", "9:16": "1152x2048", "21:9": "2352x1008", "9:21": "1008x2352"},
	"4K": {"1:1": "2880x2880", "2:3": "2336x3504", "3:2": "3504x2336", "4:3": "3264x2448", "3:4": "2448x3264", "16:9": "3840x2160", "9:16": "2160x3840", "21:9": "3808x1632", "9:21": "1632x3808"},
}

//go:embed reverse.html
var reverseHTML string

// Only the interactive panel is limited to OpenAI image IDs. Use the same
// pattern for discovery, typed IDs, saved preferences and form submission.
var panelModelID = regexp.MustCompile(`^(?:openai/)?(?:gpt-image-[0-9]+(?:\.[0-9]+)?(?:-(?:mini|flare|sunburst|latest))?(?:-[0-9]{4}-[0-9]{2}-[0-9]{2})?|chatgpt-image-latest|dall-e-[23])$`)

var premiumModel = regexp.MustCompile(`^(?:openai/)?gpt-image-2\.[56](?:-(?:flare|sunburst))?(?:-[0-9]{4}-[0-9]{2}-[0-9]{2})?$`)
var errPanelSize = errors.New("宽高须为 16 的倍数，最长边 3840，宽高比 1:3 至 3:1，总像素 655360 至 8294400")
var errPanelModel = errors.New("面板仅支持 OpenAI 图片模型，请检查模型 ID")

type panelOptions struct {
	ModelPreference string `json:"model_preference,omitempty"`
	Transparent     bool   `json:"transparent"`
	Model           string `json:"model"`
	Size            string `json:"size"`
	Quality         string `json:"quality"`
	N               int    `json:"n"`
	Tier            string `json:"tier,omitempty"`
	Ratio           string `json:"ratio,omitempty"`
}
type panelLaunch struct {
	panelOptions
	Channel string `json:"channel"`
	Mode    string `json:"mode"`
	Prompt  string `json:"prompt"`
	OutDir  string `json:"out_dir"`
}
type imagePanel struct {
	start        panelLaunch
	nonce        string
	busy         bool
	updating     bool
	last         map[string]any
	lastError    string
	reversing    bool
	reverseError string
	reverseID    string
	reverse      *reverseResult
	reverseStats reverseStats
}

func (o *panelOptions) normalize() error { return o.normalizeFor("api") }

func (o *panelOptions) normalizeFor(channel string) error {
	var err error
	o.Model = strings.TrimSpace(o.Model)
	if o.Model == "" || len(o.Model) > 256 || strings.ContainsAny(o.Model, "\r\n\x00") {
		return errors.New("请指定图片模型")
	}
	o.Model, err = resolveModel(o.Model)
	if err != nil || (o.Model != "auto" && !panelModelID.MatchString(o.Model)) {
		return errPanelModel
	}
	if channel == "codex" {
		target, e := accountTarget(o.args())
		if e != nil {
			return e
		}
		if tier := normalizeSize(o.Size); panelPresets[tier] != nil && o.Ratio != "" && o.Ratio != "auto" {
			o.Tier = tier
		}
		o.Size = target.Size
		if target.ModelPreference != "auto" {
			o.ModelPreference = target.ModelPreference
		}
		if o.Ratio != "" {
			o.Ratio = target.Ratio
		}
	} else if o.ModelPreference != "" {
		return errors.New("API 模式请使用模型参数")
	} else if o.Size, err = resolveSize(o.Size); err != nil {
		return errors.New("请填写有效的宽度和高度")
	} else if o.Size != "auto" && (premiumModel.MatchString(o.Model) || o.Model == "gpt-image-2" || o.Model == "auto") {
		w, h := dimensions(o.Size)
		if w < 1 || h < 1 || w > 3840 || h > 3840 || w%16 != 0 || h%16 != 0 || w > 3*h || h > 3*w || w*h < 655360 || w*h > 8294400 {
			return errPanelSize
		}
	}
	if o.N < 1 || o.N > 4 {
		return errors.New("一次可生成 1 到 4 张图片")
	}
	if err := validateCommon(o.args()); err != nil {
		return err
	}
	return nil
}

func (o panelOptions) args() commonArgs {
	return commonArgs{ratio: o.Ratio, modelPreference: o.ModelPreference, model: o.Model, size: o.Size, quality: o.Quality, n: o.N, maxAttempts: 1, timeout: 8 * time.Minute, transparent: o.Transparent}
}

func panelDefaultsPath(store *configStore) string {
	if ch, _ := store.channel(); ch == "codex" {
		return filepath.Join(filepath.Dir(store.path), "codex-panel-defaults.json")
	}
	return filepath.Join(filepath.Dir(store.path), "panel-defaults.json")
}

func panelDefaults(store *configStore) panelOptions {
	var o panelOptions
	ch, _ := store.channel()
	if data, err := os.ReadFile(panelDefaultsPath(store)); err == nil && json.Unmarshal(data, &o) == nil {
		if ch == "codex" {
			o.Model = "auto"
		}
		err = o.normalizeFor(ch)
		if err == errPanelModel {
			o.Model = "auto"
			err = o.normalize()
		}
		if err == errPanelSize {
			// Old releases allowed arbitrary exact pixels. Keep the model and
			// unrelated settings even when those dimensions need to be reset.
			o.Size, o.Tier, o.Ratio = "auto", "", ""
			err = o.normalize()
		}
		if err == nil {
			return o
		}
	}
	if ch == "codex" {
		return panelOptions{Model: "auto", Size: "auto", Quality: "auto", N: 1}
	}
	o = panelOptions{Model: imageDefault(), Size: defaultSize, Quality: defaultQuality, N: 1}
	if o.normalize() != nil {
		o.Model = "auto"
	}
	return o
}

func savePanelDefaults(store *configStore, o panelOptions) error {
	path := panelDefaultsPath(store)
	data, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return writeLocal(path, data, 0600)
}

func runPanel(argv []string) error {
	store, err := defaultConfigStore()
	if err != nil {
		return err
	}
	channel, err := store.channel()
	if err != nil {
		return err
	}
	p := panelLaunch{panelOptions: panelDefaults(store), Channel: channel}
	fs := flag.NewFlagSet("panel", flag.ContinueOnError)
	noBrowser := fs.Bool("no-browser", false, "only print the local panel URL")
	showDefaults := fs.Bool("show-defaults", false, "print panel defaults without launching a browser or submitting a request")
	fs.StringVar(&p.Mode, "mode", "generate", "generate or reverse")
	file := fs.String("prompt-file", "", "pre-fill the prompt from a UTF-8 file")
	fs.StringVar(&p.Prompt, "prompt", "", "pre-fill prompt")
	fs.StringVar(&p.Model, "model", p.Model, "initial image model")
	fs.StringVar(&p.Size, "size", p.Size, "initial resolution")
	if channel == "codex" {
		fs.StringVar(&p.ModelPreference, "model-preference", p.ModelPreference, "prompt-only model preference")
		fs.StringVar(&p.Ratio, "ratio", p.Ratio, "preferred aspect ratio for Codex, e.g. 9:16")
	}
	fs.StringVar(&p.Quality, "quality", p.Quality, "initial quality")
	fs.BoolVar(&p.Transparent, "transparent", p.Transparent, "initial transparent PNG setting")
	fs.IntVar(&p.N, "n", p.N, "initial variants (1-4)")
	fs.StringVar(&p.OutDir, "out-dir", defaultOutDir, "save images under this directory")
	if err = fs.Parse(argv); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("请检查面板参数")
	}
	if p.Mode != "generate" && p.Mode != "reverse" {
		return errors.New("mode must be generate or reverse")
	}
	specified := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { specified[f.Name] = true })
	if specified["size"] {
		p.Tier = ""
		if !specified["ratio"] {
			p.Ratio = ""
		}
	} else if specified["ratio"] {
		p.Tier, p.Size = "auto", "auto"
	}
	if specified["model"] && !specified["quality"] {
		if id, e := resolveModel(p.Model); e == nil && validateQuality(id, p.Quality) != nil {
			p.Quality = "high"
		}
	}
	if *showDefaults {
		printJSON(panelDefaults(store))
		return nil
	}
	if *file != "" {
		p.Prompt, err = promptValue(p.Prompt, *file)
		if err != nil {
			return err
		}
	}
	if err = p.normalizeFor(channel); err != nil {
		return err
	}
	p.OutDir, err = filepath.Abs(p.OutDir)
	if err != nil {
		return err
	}
	return launchLocalUI(*noBrowser, &p)
}

func servePanel() error {
	var p panelLaunch
	if err := json.NewDecoder(os.Stdin).Decode(&p); err != nil {
		return errors.New("缺少面板设置")
	}
	return serveLocalUI(&imagePanel{start: p, nonce: randomID()})
}

func (s *configurationServer) panelState(w http.ResponseWriter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.panel
	writeConfigJSON(w, 200, map[string]any{
		"initial": p.start, "nonce": p.nonce, "busy": p.busy, "last": p.last, "error": p.lastError,
		"reversing": p.reversing, "reverse": p.reverse, "reverse_id": p.reverseID, "reverse_error": p.reverseError,
		"reverse_stats": p.reverseStats.summary(),
		"presets":       panelPresets, "quality_hints": detailHints, "model_pattern": panelModelID.String(), "premium_pattern": premiumModel.String(),
	})
}
func panelError(w http.ResponseWriter, code int, message string) {
	writeConfigJSON(w, code, map[string]string{"message": message})
}

func (s *configurationServer) servePanelRequest(w http.ResponseWriter, r *http.Request) {
	p := s.panel
	switch r.Method + " " + r.URL.Path {
	case "GET /api/reverse-settings", "POST /api/reverse-settings":
		s.reverseSettings(w, r)
	case "POST /api/reverse":
		s.submitReverse(w, r)
	case "GET /api/update", "POST /api/update/check", "POST /api/update/apply":
		s.serveUpdate(w, r)
	case "GET /api/state":
		s.panelState(w)
	case "GET /api/models":
		ch, err := s.store.channel()
		if err != nil || ch != p.start.channelName() {
			panelError(w, 409, "配置已改变，请重新打开面板")
			return
		}
		if ch == "codex" {
			check := checkCodex(r.Context())
			if !check.Ready {
				panelError(w, 400, check.Message)
				return
			}
			writeConfigJSON(w, 200, map[string]any{"service": "codex", "auto": "auto", "images": []string{}, "warning": ""})
			return
		}
		cfg, err := s.store.Resolve(true)
		if err != nil {
			panelError(w, 400, err.Error())
			return
		}
		ids, code, err := fetchModelList(r.Context(), cfg.APIURL, cfg.APIKey, 15*time.Second)
		images := []string{}
		vision := []string{}
		warning := ""
		if err != nil || code < 200 || code >= 300 {
			warning = "未获取到模型列表，可填写 OpenAI 图片模型 ID 或刷新。"
			if code == 401 || code == 403 {
				warning = "服务拒绝访问，请检查 API 配置。"
			}
		} else {
			for _, id := range displayModelIDs(ids, cfg.APIKey) {
				if slices.Contains(visionModels, id) {
					vision = append(vision, id)
				}
				if panelModelID.MatchString(id) {
					images = append(images, id)
				}
			}
			if len(images) == 0 {
				warning = "当前列表没有 OpenAI 图片模型，请检查模型权限。"
			}
		}
		writeConfigJSON(w, 200, map[string]any{"images": images, "vision": vision, "auto": listedImageModel(images), "service": cfg.APIURL, "warning": warning})
	case "POST /api/defaults", "POST /api/codex-preview":
		var opt panelOptions
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&opt) != nil || opt.normalizeFor(p.start.channelName()) != nil {
			panelError(w, 400, "设置无效")
			return
		}
		ch, err := s.store.channel()
		if err != nil || ch != p.start.channelName() || ch == "codex" && opt.Model != "auto" {
			panelError(w, 409, "请重新打开面板并确认服务设置")
			return
		}
		if r.URL.Path == "/api/codex-preview" {
			if ch != "codex" {
				panelError(w, 400, "仅适用于账号模式")
				return
			}
			target, err := accountTarget(opt.args())
			if err != nil {
				panelError(w, 400, err.Error())
				return
			}
			writeConfigJSON(w, 200, map[string]any{"target": target, "hints": target.hints(opt.Transparent)})
			return
		}
		if err := savePanelDefaults(s.store, opt); err != nil {
			panelError(w, 500, "无法保存面板偏好")
			return
		}
		writeConfigJSON(w, 200, map[string]bool{"saved": true})
	case "POST /api/generate":
		s.submitPanel(w, r)
	case "GET /api/output":
		idx, err := strconv.Atoi(r.URL.Query().Get("i"))
		s.mu.Lock()
		outputs, _ := p.last["outputs"].([]string)
		s.mu.Unlock()
		if err != nil || idx < 0 || idx >= len(outputs) {
			http.NotFound(w, r)
			return
		}
		file, err := os.Open(outputs[idx])
		if err != nil {
			panelError(w, 404, "文件已移动或删除")
			return
		}
		defer file.Close()
		var head [512]byte
		n, _ := file.Read(head[:])
		kind := http.DetectContentType(head[:n])
		if !strings.HasPrefix(kind, "image/") {
			panelError(w, 422, "无法预览文件")
			return
		}
		w.Header().Set("Content-Type", kind)
		_, _ = w.Write(head[:n])
		_, _ = io.Copy(w, file)
	case "POST /api/folder":
		dir := p.start.OutDir
		if err := os.MkdirAll(dir, 0755); err != nil {
			panelError(w, 500, "无法打开输出目录")
			return
		}
		program := "explorer.exe"
		if runtime.GOOS == "darwin" {
			program = "/usr/bin/open"
		}
		cmd := exec.Command(program, dir)
		if err := cmd.Start(); err != nil {
			panelError(w, 500, "无法打开输出目录")
			return
		}
		go cmd.Wait()
		writeConfigJSON(w, 200, map[string]bool{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

// Store only files explicitly uploaded to this request. A browser cannot supply
// local input paths or change the output directory selected at launch.
func panelInputs(r *http.Request, dir string) ([]string, error) {
	var inputs []string
	files := r.MultipartForm.File["image"]
	if len(files) > 4 {
		return nil, errors.New("最多选择 4 张参考图")
	}
	var total int64
	for i, h := range files {
		total += h.Size
		if total > 40<<20 {
			return nil, errors.New("参考图合计不能超过 40 MB")
		}
		f, err := h.Open()
		if err != nil {
			return nil, errors.New("参考图读取失败")
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			return nil, errors.New("无法读取参考图")
		}
		ext := imageExtensions[http.DetectContentType(data)]
		if ext == "" {
			return nil, errors.New("参考图需为 PNG、JPEG 或 WebP")
		}
		path := filepath.Join(dir, fmt.Sprintf("ref-%d%s", i, ext))
		if err := os.WriteFile(path, data, 0600); err != nil {
			return nil, errors.New("无法暂存参考图")
		}
		inputs = append(inputs, path)
	}
	return inputs, nil
}

func (s *configurationServer) submitPanel(w http.ResponseWriter, r *http.Request) {
	p := s.panel
	r.Body = http.MaxBytesReader(w, r.Body, 42<<20)
	if r.ParseMultipartForm(8<<20) != nil {
		panelError(w, 400, "请求无效或参考图合计超过 40 MB")
		return
	}
	defer r.MultipartForm.RemoveAll()
	form := r.PostForm
	var opt panelOptions
	if json.Unmarshal([]byte(form.Get("options")), &opt) != nil || opt.normalizeFor(p.start.channelName()) != nil {
		panelError(w, 400, "请检查图片参数")
		return
	}
	prompt := strings.TrimSpace(form.Get("prompt"))
	if prompt == "" {
		panelError(w, 400, "请先填写提示词")
		return
	}
	cfg, err := s.panelService(form.Get("service"))
	if err != nil {
		panelError(w, 409, err.Error())
		return
	}
	if cfg.Source == "codex" && opt.Model != "auto" {
		panelError(w, 400, errCodexModel)
		return
	}
	temp, err := os.MkdirTemp("", "codex-image-refs-*")
	if err != nil {
		panelError(w, 500, "无法创建临时文件夹")
		return
	}
	defer os.RemoveAll(temp)
	images, err := panelInputs(r, temp)
	if err != nil {
		panelError(w, 400, err.Error())
		return
	}
	s.mu.Lock()
	if p.busy || p.updating || form.Get("nonce") != p.nonce {
		s.mu.Unlock()
		panelError(w, 409, "已有请求在处理或已经提交，请刷新查看结果")
		return
	}
	p.busy = true
	p.nonce = randomID()
	p.lastError = ""
	p.start.panelOptions = opt
	p.start.Prompt = prompt
	s.mu.Unlock()
	args := opt.args()
	args.panelConfig = &cfg
	dest := filepath.Join(p.start.OutDir, "image-"+time.Now().Format("20060102-150405")+"-"+randomID()[:8]+".png")
	var result map[string]any
	if len(images) > 0 {
		result, err = edit(prompt, images, "", dest, args)
	} else {
		result, err = generate(prompt, dest, args)
	}
	s.mu.Lock()
	p.busy = false
	if err != nil {
		p.lastError = err.Error()
		if opt.Transparent && (p.lastError == "图片服务返回 HTTP 400" || p.lastError == "图片服务返回 HTTP 422") {
			p.lastError += "。请确认所选模型和服务支持透明 PNG 及当前尺寸"
		}
	} else {
		p.last = result
	}
	s.mu.Unlock()
	s.panelState(w)
}
