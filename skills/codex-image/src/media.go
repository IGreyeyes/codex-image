package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

func imageDefault() string {
	if m := strings.TrimSpace(os.Getenv("CODEX_IMAGE_DEFAULT_MODEL")); m != "" {
		return m
	}
	return "auto"
}

// Chat only inherits model selection, never count, transparency, quality or pixels.
func chatModel(store *configStore) string {
	if store != nil {
		if _, err := os.Stat(panelDefaultsPath(store)); err == nil {
			return panelDefaults(store).Model
		}
	}
	return imageDefault()
}

func runModels(argv []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	all := fs.Bool("all", false, "include other model IDs")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("models accepts only --all")
	}
	cfg, err := resolveSettings(true)
	if err != nil {
		return err
	}
	if cfg.Source == "codex" {
		printJSON(map[string]any{"channel": "codex", "panel": checkCodex(context.Background()), "message": "Codex 自动选择图片模型，无法列出或指定具体型号。"})
		return nil
	}
	ids, status, err := fetchModelList(context.Background(), cfg.APIURL, cfg.APIKey, 20*time.Second)
	if status == 0 {
		return errors.New("无法连接模型列表接口")
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("模型列表接口返回 HTTP %d", status)
	}
	if err != nil {
		return errors.New("服务未返回兼容的模型列表")
	}
	ids = displayModelIDs(ids, cfg.APIKey)
	images, videos, other := []string{}, []string{}, []string{}
	for _, id := range ids {
		switch {
		case isProbablyVideoModel(id):
			videos = append(videos, id)
		case isProbablyImageModel(id):
			images = append(images, id)
		default:
			other = append(other, id)
		}
	}
	store, _ := defaultConfigStore()
	m := chatModel(store)
	auto := listedImageModel(ids)
	if m == "auto" {
		m = auto
	} else if name, e := resolveModel(m); e == nil {
		m = name
	}
	v, err := resolveVideoModel("")
	if err != nil {
		return err
	}
	out := map[string]any{
		"auto_image": auto, "images": images, "videos": videos, "total": len(ids),
		"defaults":       map[string]string{"image": m, "video": v},
		"default_listed": map[string]bool{"image": slices.Contains(ids, m), "video": slices.Contains(ids, v)},
	}
	if *all {
		out["other"] = other
	}
	printJSON(out)
	return nil
}

type imageSpec struct {
	payload map[string]any
	fields  map[string]string
	note    string
}

func imageRequest(prompt string, cfg settings, args commonArgs) (imageSpec, error) {
	var spec imageSpec
	model, err := resolveModel(selectedImageModel(cfg, args))
	if err != nil {
		return spec, err
	}
	size, err := resolveSize(args.size)
	if err != nil {
		return spec, err
	}
	if args.dryRun && args.model == "auto" && (args.quality == "xhigh" || args.quality == "max") {
		// Show an eligible example only. Dry runs never query the provider.
		model = imagePriority[0]
	}
	if err := validateQuality(model, args.quality); err != nil {
		return spec, err
	}
	fields := map[string]string{"model": model, "prompt": prompt, "size": size, "quality": args.quality, "n": strconv.Itoa(args.n)}
	if args.transparent {
		fields["background"] = "transparent"
		fields["output_format"] = "png"
	}
	if isGrokImage(model) {
		if size != "auto" {
			w, h := dimensions(size)
			fields["resolution"] = "1k"
			if max(w, h) >= 1536 {
				fields["resolution"] = "2k"
			}
			if max(w, h) >= 3000 {
				spec.note = "Grok 请求使用 2k 档，最终分辨率以实际文件为准。"
			}
		}
		if model != defaultGrokModel {
			delete(fields, "quality")
		} else if args.quality == "high" {
			fields["quality"] = "auto"
			spec.note += " Grok 2.0 的 high 参数按 auto 发送。"
		}
	}
	spec.fields = fields
	spec.payload = map[string]any{}
	for k, v := range fields {
		spec.payload[k] = v
	}
	spec.payload["n"] = args.n
	return spec, nil
}
func dimensions(size string) (w, h int) { fmt.Sscanf(size, "%dx%d", &w, &h); return }

// A PNG with an alpha channel can still contain only opaque pixels.
func verifyTransparentPNG(data []byte, cfg image.Config, format string) string {
	if format != "png" {
		return "not_png"
	}
	if cfg.Height <= 0 || cfg.Width <= 0 || cfg.Width > (32<<20)/cfg.Height {
		return "unknown"
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return "unknown"
	}
	if v, ok := img.(interface{ Opaque() bool }); ok && v.Opaque() {
		return "opaque"
	}
	switch img.(type) {
	case *image.NRGBA, *image.NRGBA64, *image.RGBA, *image.RGBA64:
		return "transparent"
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a < 65535 {
				return "transparent"
			}
		}
	}
	return "opaque"
}

func (spec imageSpec) result(images [][]byte, outputs []string) map[string]any {
	result := map[string]any{"outputs": outputs}
	for _, k := range []string{"model", "size", "quality", "resolution"} {
		if v, ok := spec.fields[k]; ok {
			result[k] = v
		}
	}
	if spec.note != "" {
		result["note"] = strings.TrimSpace(spec.note)
	}
	sizes := make([]string, len(images))
	var checks []string
	if spec.fields["background"] == "transparent" {
		result["background"] = "transparent"
		checks = make([]string, len(images))
		result["transparency"] = checks
	}
	var warnings []string
	for i, data := range images {
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if checks != nil {
			checks[i] = "unknown"
			if err == nil {
				checks[i] = verifyTransparentPNG(data, cfg, format)
			}
			switch checks[i] {
			case "opaque":
				warnings = append(warnings, fmt.Sprintf("第 %d 张没有透明像素，服务可能未支持透明背景", i+1))
			case "not_png":
				warnings = append(warnings, fmt.Sprintf("第 %d 张未返回 PNG，无法确认透明背景", i+1))
			case "unknown":
				warnings = append(warnings, fmt.Sprintf("第 %d 张无法验证透明像素", i+1))
			}
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("第 %d 张无法识别像素尺寸，请检查输出文件", i+1))
			continue
		}
		sizes[i] = fmt.Sprintf("%dx%d", cfg.Width, cfg.Height)
		if i == 0 {
			result["actual_size"] = sizes[i]
			result["actual_format"] = format
			result["actual_quality"] = qualityBand(cfg.Width, cfg.Height)
		}
		if asked := spec.fields["size"]; asked != "auto" && sizes[i] != asked {
			warnings = append(warnings, fmt.Sprintf("第 %d 张请求 %s，实际 %s", i+1, asked, sizes[i]))
		}
	}
	if len(sizes) > 1 {
		result["actual_sizes"] = sizes
	}
	if len(warnings) > 0 {
		result["warning"] = strings.Join(warnings, "。")
	}
	return result
}
