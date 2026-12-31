package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// These settings describe the user's intent. They never replace the built-in
// tool's actual model, quality or size parameters.
type codexTarget struct {
	Size            string `json:"size"`
	Ratio           string `json:"ratio"`
	Quality         string `json:"quality"`
	ModelPreference string `json:"model_preference"`
	slope           float64
}

var detailHints = map[string]string{
	"low":    "低，简洁的草稿层次，以大形和主要色块为主，减少微小纹理",
	"medium": "中，轮廓清楚，保留自然的材质与适量细节",
	"high":   "高，高清细节，边缘清晰，材质和光影自然",
	"xhigh":  "超高，呈现细微材质、干净的边缘与细腻的明暗过渡，避免过度锐化",
	"max":    "极致，在原有画风内尽可能精细地完成局部纹理、微小结构、边缘与光影过渡，避免噪点和锐化光晕",
}

func reducedRatio(w, h int) string {
	a, b := w, h
	for b != 0 {
		a, b = b, a%b
	}
	if a <= 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d", w/a, h/a)
}

var ratioPattern = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]+)?|√2):(?:[0-9]+(?:\.[0-9]+)?|√2)$`)

func ratioValue(r string) (float64, error) {
	invalid := errors.New("请填写有效画幅比例，例如 16:9 或 9:16")
	if len(r) > 48 || !ratioPattern.MatchString(r) {
		return 0, invalid
	}
	number := func(s string) float64 {
		if s == "√2" {
			return math.Sqrt2
		}
		n, _ := strconv.ParseFloat(s, 64)
		return n
	}
	x, y, _ := strings.Cut(r, ":")
	v := number(x) / number(y)
	if !(v > 0) || math.IsInf(v, 0) {
		return 0, invalid
	}
	return v, nil
}

func accountTarget(args commonArgs) (codexTarget, error) {
	var t codexTarget
	if args.model != "auto" {
		return t, errors.New(errCodexModel)
	}
	model := args.modelPreference
	if model == "" {
		model = "auto"
	}
	if model != "auto" {
		id, err := resolveModel(model)
		if err != nil || !slices.Contains(imagePriority, id) {
			return t, errors.New("账号模式的型号偏好仅支持面板列出的 GPT Image 型号")
		}
		model = id
	}
	t.ModelPreference = model
	t.Quality = args.quality
	if t.Quality != "auto" && detailHints[t.Quality] == "" {
		return t, errors.New("未知的画质偏好")
	}
	r := strings.NewReplacer("：", ":", "∶", ":", " ", "").Replace(strings.TrimSpace(args.ratio))
	var err error
	if r != "" && r != "auto" {
		t.slope, err = ratioValue(r)
		if err != nil {
			return t, err
		}
		t.Ratio = r
	} else {
		t.Ratio = "auto"
	}
	t.Size, err = resolveSize(args.size)
	if err != nil {
		return t, err
	}
	if tier := normalizeSize(args.size); t.slope > 0 && panelPresets[tier] != nil {
		if pixels := panelPresets[tier][t.Ratio]; pixels != "" {
			t.Size = pixels
		} else {
			if t.slope < 1.0/3 || t.slope > 3 {
				return t, errors.New("选择尺寸档位时，画幅需在 1:3 至 3:1 之间")
			}
			edge := map[string]int{"1K": 1024, "2K": 2048, "4K": 3840}[tier]
			if t.slope >= 1 {
				t.Size = fmt.Sprintf("%dx%d", edge, int(math.Round(float64(edge)/t.slope)))
			} else {
				t.Size = fmt.Sprintf("%dx%d", int(math.Round(float64(edge)*t.slope)), edge)
			}
		}
	}
	if t.Size != "auto" {
		w, h := dimensions(t.Size)
		if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
			return t, errors.New("期望宽高需为 1 至 16384 的整数")
		}
		slope := float64(w) / float64(h)
		if t.Ratio == "auto" {
			t.Ratio = reducedRatio(w, h)
			t.slope = slope
		} else if math.Abs(slope/t.slope-1) > 0.01 {
			return t, errors.New("期望像素和画幅比例不一致，请使用对应的宽高或将尺寸设为自动")
		}
	}
	return t, nil
}

func (t codexTarget) hints(transparent bool) string {
	var parts []string
	if t.Ratio != "auto" {
		orientation := "正方形"
		if t.slope > 1 {
			orientation = "横向"
		} else if t.slope < 1 {
			orientation = "竖向"
		}
		parts = append(parts, fmt.Sprintf("采用%s构图，画布宽高比为 %s，画面铺满整个画布，不用留白或黑边模拟比例。", orientation, t.Ratio))
	}
	if t.Size != "auto" {
		parts = append(parts, "目标输出尺寸为 "+strings.Replace(t.Size, "x", "×", 1)+" 像素（宽×高）。若无法输出该尺寸，请优先保持指定宽高比。")
	}
	if q := detailHints[t.Quality]; q != "" {
		parts = append(parts, "画质偏好为"+q+"。")
	}
	if transparent {
		parts = append(parts, "需要真实透明背景。")
	}
	if t.ModelPreference != "auto" {
		parts = append(parts, "用户偏好图片型号 "+t.ModelPreference+"，如果无法指定则允许自动选择。")
	}
	if len(parts) == 0 {
		return ""
	}
	return "以下为生成要求，请勿把这些设置写进画面。\n" + strings.Join(parts, "\n")
}

// Only accept narrowly defined, nonpersonal values from the optional per-image
// metadata. Do not log the full object, prompts, account identifiers or paths.
var reportModel = regexp.MustCompile(`^(?:openai/)?(?:gpt-image|chatgpt-image)(?:-[a-z0-9.]{1,18}){0,5}$`)

func imageSignals(meta map[string]json.RawMessage) map[string]string {
	values := map[string]string{}
	for _, k := range []string{"model", "image_model", "imageModel", "model_id", "modelId", "effective_model", "effectiveModel", "model_slug", "quality", "image_quality", "imageQuality", "effective_quality", "effectiveQuality"} {
		var v string
		if raw := meta[k]; len(raw) == 0 || len(raw) > 96 || json.Unmarshal(raw, &v) != nil {
			continue
		}
		if strings.HasSuffix(strings.ToLower(k), "quality") {
			if v == "auto" || detailHints[v] != "" {
				values[k] = v
			}
		} else if reportModel.MatchString(v) {
			values[k] = v
		}
	}
	return values
}

type imageCheck struct {
	Size       string            `json:"actual_size"`
	Ratio      string            `json:"actual_ratio"`
	SizeMatch  *bool             `json:"size_match,omitempty"`
	RatioMatch *bool             `json:"ratio_match,omitempty"`
	RatioError *float64          `json:"ratio_error_percent,omitempty"`
	Reported   map[string]string `json:"reported,omitempty"`
}

func (t codexTarget) measure(w, h int, meta map[string]json.RawMessage) imageCheck {
	check := imageCheck{Size: fmt.Sprintf("%dx%d", w, h), Ratio: reducedRatio(w, h), Reported: imageSignals(meta)}
	if t.Size != "auto" {
		ok := t.Size == check.Size
		check.SizeMatch = &ok
	}
	if t.slope > 0 {
		pct := math.Abs(float64(w)/float64(h)/t.slope-1) * 100
		ok := pct < 1e-9
		check.RatioMatch = &ok
		check.RatioError = &pct
	}
	return check
}
