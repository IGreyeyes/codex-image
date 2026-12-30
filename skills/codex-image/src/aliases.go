// Adapted from daifei-0/codex-image2-5-skill @ 4b0addd (see ../LICENSE-image2-5).
package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const (
	defaultGrokModel  = "grok-imagine-image-2.0"
	defaultVideoModel = "grok-imagine-video"
)

var sizePresets = map[string]string{
	"1K": "1024x1024",
	"2K": "2048x2048",
	"4K": "3840x2160",
}

// Grok 别名仍用表。GPT Image 版本号（2.5、2.6、2.7…）由 resolveGPTImage 按规则生成，不必每次改表。
var modelAliases = []struct {
	alias string
	id    string
}{
	{"grok-imagine-image-quality", "grok-imagine-image-quality"},
	{"grok imagine image quality", "grok-imagine-image-quality"},
	{"grok imagine quality", "grok-imagine-image-quality"},
	{"grok quality", "grok-imagine-image-quality"},
	{"imagine quality", "grok-imagine-image-quality"},
	{"grok 高质量", "grok-imagine-image-quality"},
	{"grok 高质量版", "grok-imagine-image-quality"},
	{"grok 质量版", "grok-imagine-image-quality"},
	{"grok-imagine-image-2.0", "grok-imagine-image-2.0"},
	{"grok imagine image 2.0", "grok-imagine-image-2.0"},
	{"grok imagine 2.0", "grok-imagine-image-2.0"},
	{"grok imagine image 2", "grok-imagine-image-2.0"},
	{"grok 2.0", "grok-imagine-image-2.0"},
	{"grok 2", "grok-imagine-image-2.0"},
	{"imagine 2.0", "grok-imagine-image-2.0"},
	{"grok-imagine", "grok-imagine"},
	{"grok imagine", "grok-imagine"},
	{"grok", defaultGrokModel},
	{"chatgpt-image-latest", "chatgpt-image-latest"},
	{"chatgpt image latest", "chatgpt-image-latest"},
	{"chatgpt latest", "chatgpt-image-latest"},
	{"image latest", "chatgpt-image-latest"},
	{"latest", "chatgpt-image-latest"},
	{"最新", "chatgpt-image-latest"},
	{"最新模型", "chatgpt-image-latest"},
}

// resolveSize 接受 1K/2K/4K、auto，或 WIDTHxHEIGHT。发给上游的永远是后两种。
func resolveSize(size string) (string, error) {
	size = normalizeSize(size)
	if size == "" {
		size = "1K"
	}
	if preset, ok := sizePresets[strings.ToUpper(size)]; ok {
		return preset, nil
	}
	if strings.EqualFold(size, "auto") {
		return "auto", nil
	}
	parts := strings.Split(strings.ToLower(size), "x")
	if len(parts) != 2 {
		return "", errors.New("size must be 1K, 2K, 4K, auto, or WIDTHxHEIGHT")
	}
	w, e1 := strconv.Atoi(parts[0])
	h, e2 := strconv.Atoi(parts[1])
	if e1 != nil || e2 != nil || w < 1 || h < 1 {
		return "", errors.New("size must be 1K, 2K, 4K, auto, or WIDTHxHEIGHT")
	}
	return fmt.Sprintf("%dx%d", w, h), nil
}

func normalizeWidth(value string) string {
	return strings.Map(func(character rune) rune {
		if character >= '！' && character <= '～' {
			return character - 0xFEE0
		}
		return character
	}, value)
}

func normalizeKey(value string) string {
	value = strings.ToLower(normalizeWidth(value))
	value = strings.NewReplacer("-", "", "_", "").Replace(value)
	return strings.Join(strings.Fields(value), "")
}

func normalizeSize(size string) string {
	size = strings.ToUpper(strings.Join(strings.Fields(normalizeWidth(size)), ""))
	size = strings.ReplaceAll(size, "×", "X")
	switch size {
	case "一K":
		return "1K"
	case "二K", "两K":
		return "2K"
	case "四K":
		return "4K"
	}
	return size
}

func isVideoModel(model string) bool {
	key := normalizeKey(model)
	return strings.HasPrefix(key, "sora") || strings.Contains(key, "video") || strings.Contains(key, "视频")
}

func isGrokImage(model string) bool {
	k := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(k, "grok-imagine") && !isVideoModel(k)
}

func currentDefaultModel() string {
	if value := strings.TrimSpace(os.Getenv("CODEX_IMAGE_DEFAULT_MODEL")); value != "" {
		return value
	}
	return preferredModel
}

func currentDefaultVideoModel() string {
	if value := strings.TrimSpace(os.Getenv("CODEX_VIDEO_DEFAULT_MODEL")); value != "" {
		return value
	}
	return defaultVideoModel
}

func defaultGPTBase() string {
	id := strings.ToLower(strings.TrimSpace(currentDefaultModel()))
	id = strings.TrimSuffix(id, "-flare")
	id = strings.TrimSuffix(id, "-sunburst")
	if strings.HasPrefix(id, "gpt-image-") {
		return id
	}
	return preferredModel
}

func rewriteSpokenDigits(value string) string {
	var built strings.Builder
	for _, character := range value {
		switch character {
		case '零', '〇', '○':
			built.WriteByte('0')
		case '一', '壹':
			built.WriteByte('1')
		case '二', '两', '兩', '贰':
			built.WriteByte('2')
		case '三', '叁':
			built.WriteByte('3')
		case '四', '肆':
			built.WriteByte('4')
		case '五', '伍':
			built.WriteByte('5')
		case '六', '陆', '陸':
			built.WriteByte('6')
		case '七', '柒':
			built.WriteByte('7')
		case '八', '捌':
			built.WriteByte('8')
		case '九', '玖':
			built.WriteByte('9')
		case '点', '點', '．':
			built.WriteByte('.')
		default:
			built.WriteRune(character)
		}
	}
	return built.String()
}

func splitGPTVariant(key string) (rest, variant string) {
	type suffix struct {
		token string
		id    string
	}
	for _, item := range []suffix{
		{normalizeKey("闪焰版"), "-flare"},
		{normalizeKey("日耀版"), "-sunburst"},
		{normalizeKey("flare"), "-flare"},
		{normalizeKey("sunburst"), "-sunburst"},
		{normalizeKey("闪焰"), "-flare"},
		{normalizeKey("日耀"), "-sunburst"},
	} {
		if item.token != "" && strings.HasSuffix(key, item.token) {
			return strings.TrimSuffix(key, item.token), item.id
		}
	}
	return key, ""
}

func stripGPTPrefix(key string) string {
	for _, prefix := range []string{"以麦", "gptimage", "gpt", "image", "img"} {
		if strings.HasPrefix(key, prefix) {
			key = strings.TrimPrefix(key, prefix)
			break
		}
	}
	if strings.HasPrefix(key, "g") && looksLikeVersion(key[1:]) {
		return key[1:]
	}
	return key
}

func gptImageID(version, variant string) string {
	if version == "" {
		return defaultGPTBase() + variant
	}
	major, minor, ok := strings.Cut(version, ".")
	if !ok || minor == "0" {
		return "gpt-image-" + major + variant
	}
	return "gpt-image-" + version + variant
}

func looksLikeVersion(value string) bool {
	if value == "" {
		return false
	}
	major, minor, ok := strings.Cut(value, ".")
	if !ok {
		_, err := strconv.Atoi(value)
		return err == nil
	}
	if major == "" || minor == "" {
		return false
	}
	_, e1 := strconv.Atoi(major)
	_, e2 := strconv.Atoi(minor)
	return e1 == nil && e2 == nil
}

func resolveGPTImage(model string) (string, bool) {
	key := normalizeKey(rewriteSpokenDigits(model))
	rest, variant := splitGPTVariant(key)
	rest = stripGPTPrefix(rest)
	if rest == "" {
		if variant != "" || key == "gpt" || key == "gptimage" {
			return gptImageID("", variant), true
		}
		return "", false
	}
	if !looksLikeVersion(rest) {
		return "", false
	}
	return gptImageID(rest, variant), true
}

// resolveModel 把对话里的叫法收成网关生图模型名。视频模型请用 video 命令；认不出的原样传。
func resolveModel(model string) (string, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return currentDefaultModel(), nil
	}
	if isVideoModel(model) {
		return "", errors.New("this is a video model; use the video command")
	}
	key := normalizeKey(rewriteSpokenDigits(model))
	if key == "高质量" || key == "高清" || key == "highquality" {
		return "", errors.New("quality alone does not select a model; keep the current model and use --quality high, or explicitly choose Grok 高质量")
	}
	for _, item := range modelAliases {
		if key == normalizeKey(item.alias) {
			return item.id, nil
		}
	}
	if id, ok := resolveGPTImage(model); ok {
		return id, nil
	}
	return model, nil
}

func resolveVideoModel(model string) (string, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		model = currentDefaultVideoModel()
	}
	key := normalizeKey(rewriteSpokenDigits(model))
	if key == "高质量" || key == "高清" || key == "highquality" {
		return "", errors.New("quality alone does not select a video model")
	}
	for _, item := range []struct {
		alias string
		id    string
	}{
		{"grok-imagine-video-1.5-preview", "grok-imagine-video-1.5-preview"},
		{"grok-imagine-video-1.5", "grok-imagine-video-1.5"},
		{"grok imagine video 1.5", "grok-imagine-video-1.5"},
		{"grok video 1.5", "grok-imagine-video-1.5"},
		{"grok 视频 1.5", "grok-imagine-video-1.5"},
		{"grok-imagine-video", "grok-imagine-video"},
		{"grok imagine video", "grok-imagine-video"},
		{"grok", defaultVideoModel},
		{"grok video", "grok-imagine-video"},
		{"grok 视频", "grok-imagine-video"},
		{"sora-2", "sora-2"},
		{"sora2", "sora-2"},
		{"sora 2", "sora-2"},
		{"sora", "sora-2"},
		{"video", currentDefaultVideoModel()},
		{"视频", currentDefaultVideoModel()},
		{"生成视频", currentDefaultVideoModel()},
	} {
		if key == normalizeKey(item.alias) {
			return item.id, nil
		}
	}
	if isVideoModel(model) {
		return model, nil
	}
	if id, _ := resolveModel(model); isGrokImage(id) || strings.HasPrefix(id, "gpt-image-") || id == "chatgpt-image-latest" {
		return "", fmt.Errorf("%s is an image model; use generate, not video", id)
	}
	return model, nil
}

func resolveVideoSize(size string) (pixels, band, note string, err error) {
	size = normalizeSize(size)
	if size == "" {
		size = "1K"
	}
	switch strings.ToUpper(size) {
	case "1K", "AUTO", "720P", "720":
		return "1280x720", "1K", "", nil
	case "2K", "1080P", "1080":
		return "1920x1080", "2K", "", nil
	case "4K", "2160P", "2160":
		return "1920x1080", "4K", "4K 快捷档实际请求 1920x1080，不是原生 4K", nil
	case "480P", "480":
		return "848x480", "480p", "", nil
	}
	if strings.Contains(strings.ToLower(size), "x") {
		parts := strings.Split(strings.ToLower(size), "x")
		if len(parts) == 2 {
			w, e1 := strconv.Atoi(parts[0])
			h, e2 := strconv.Atoi(parts[1])
			if e1 == nil && e2 == nil && w > 0 && h > 0 {
				return fmt.Sprintf("%dx%d", w, h), requestedBand(size), "", nil
			}
		}
	}
	return "", "", "", errors.New("video size must be 1K, 2K, 4K, 480p/720p/1080p, or WIDTHxHEIGHT")
}

func requestedBand(size string) string {
	size = normalizeSize(size)
	u := strings.ToUpper(size)
	if u == "1K" || u == "2K" || u == "4K" {
		return u
	}
	if strings.EqualFold(size, "auto") || size == "" {
		return "1K"
	}
	resolved, err := resolveSize(size)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.ToLower(resolved), "x")
	if len(parts) != 2 {
		return ""
	}
	w, e1 := strconv.Atoi(parts[0])
	h, e2 := strconv.Atoi(parts[1])
	if e1 != nil || e2 != nil {
		return ""
	}
	return qualityBand(w, h)
}

func qualityBand(w, h int) string {
	long := w
	if h > w {
		long = h
	}
	switch {
	case long >= 3000:
		return "4K"
	case long >= 1800:
		return "2K"
	default:
		return "1K"
	}
}

func isProbablyImageModel(id string) bool {
	key := strings.ToLower(id)
	if isProbablyVideoModel(id) {
		return false
	}
	return strings.Contains(key, "seedream") || strings.Contains(key, "nano-banana") || strings.Contains(key, "image") || strings.Contains(key, "dall") || strings.Contains(key, "flux") || strings.Contains(key, "imagen") || strings.Contains(key, "grok-imagine")
}

func isProbablyVideoModel(id string) bool {
	key := strings.ToLower(id)
	return strings.HasPrefix(key, "veo") || strings.Contains(key, "seedance") || strings.Contains(key, "video") || strings.Contains(key, "sora") || strings.Contains(key, "kling") || strings.Contains(key, "runway") || strings.Contains(key, "luma") || strings.Contains(key, "jimeng") || strings.Contains(key, "即梦")
}
