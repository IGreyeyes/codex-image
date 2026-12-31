package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const codexLabel = "Codex 自动选择"
const errCodexModel = "账号模式由 Codex 自动选择模型，无法指定日耀、闪焰等型号。请使用自动选择或切换 API 服务"

// Use only the completed image item. Never interpret agent text as a path.
// Some clients supply only a saved file instead of inline base64.
func codexBytes(item codexItem) ([]byte, error) {
	raw := item.Result
	if strings.HasPrefix(raw, "data:image/") {
		_, raw, _ = strings.Cut(raw, ",")
	}
	var data []byte
	var err error
	if raw != "" {
		data, err = base64.StdEncoding.DecodeString(raw)
	} else if item.SavedPath != "" {
		home := os.Getenv("CODEX_HOME")
		if home == "" {
			user, e := os.UserHomeDir()
			if e != nil {
				return nil, e
			}
			home = filepath.Join(user, ".codex")
		}
		root, e := filepath.EvalSymlinks(filepath.Join(home, "generated_images"))
		target, e2 := filepath.EvalSymlinks(item.SavedPath)
		rel, e3 := filepath.Rel(root, target)
		if e != nil || e2 != nil || e3 != nil || !filepath.IsLocal(rel) || !filepath.IsAbs(target) {
			return nil, errors.New("Codex 没有返回图片数据或可验证的生成文件，请查看 Codex 的生成目录")
		}
		file, e := os.Open(target)
		if e != nil {
			return nil, errors.New("无法读取 Codex 已生成的图片")
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, 64<<20))
	}
	if err != nil || len(data) == 0 {
		return nil, errors.New("Codex 未返回可读取的图片，请检查生成目录")
	}
	cfg, format, e := image.DecodeConfig(bytes.NewReader(data))
	if e != nil || format != "png" || cfg.Height < 1 || cfg.Width < 1 || cfg.Width > (32<<20)/cfg.Height {
		return nil, errors.New("Codex 未返回受支持的 PNG 图片，请在 Codex 中检查生成记录")
	}
	if _, _, err = image.Decode(bytes.NewReader(data)); err != nil {
		return nil, errors.New("Codex 返回的图片不完整，请在 Codex 中检查生成记录")
	}
	return data, nil
}

func codexImages(prompt string, refs []string, mask string, paths []string, args commonArgs) (map[string]any, error) {
	target, err := accountTarget(args)
	if err != nil {
		return nil, err
	}
	if mask != "" {
		return nil, errors.New("账号模式不支持蒙版，请改用 API 服务或在提示词中描述要编辑的区域")
	}
	if len(refs) > 4 {
		return nil, errors.New("账号模式每次最多支持 4 张参考图")
	}
	for _, path := range paths {
		if !strings.EqualFold(filepath.Ext(path), ".png") {
			return nil, errors.New("账号模式请使用 .png 输出路径")
		}
	}
	text := prompt
	if hints := target.hints(args.transparent); hints != "" {
		text += "\n\n" + hints
	}
	if args.dryRun {
		return map[string]any{"dry_run": true, "channel": "codex", "target": target, "model": codexLabel, "prompt": text, "transparent": args.transparent, "images": refs, "outputs": paths}, nil
	}
	instruction := "仅使用内置 image_gen.imagegen，调用一次，生成一张 PNG。把用户提供的完整画面描述连同附带的尺寸、画幅、画质等生成要求原样传给内置工具的提示词，不能设置的请求参数保持自动。若内置工具不可用，立即停止。"
	if len(refs) > 0 {
		instruction += fmt.Sprintf("编辑随附图片，按顺序使用全部 %d 张，设置 num_last_images_to_include=%d。", len(refs), len(refs))
	}
	if args.transparent {
		instruction += "设置 transparent_background=true。"
	} else {
		instruction += "设置 transparent_background=false。"
	}
	fields := map[string]string{"model": codexLabel, "size": target.Size, "quality": args.quality}
	if args.transparent {
		fields["background"] = "transparent"
	}
	spec := imageSpec{fields: fields, note: "型号和画质为提示词偏好。实际尺寸与画幅来自原始 PNG。"}
	var checks []imageCheck
	var images [][]byte
	var outputs []string
	// One turn per requested variant. Save before starting another, never replay
	// an ambiguous submission or discard earlier successes on a partial failure.
	for _, path := range paths {
		ctx, cancel := context.WithTimeout(context.Background(), args.timeout)
		var data []byte
		var check imageCheck
		err = withCodex(ctx, false, func(c *codexClient, dir string) error {
			item, e := c.turn(dir, instruction, text, refs, false)
			if e != nil {
				return e
			}
			data, e = codexBytes(item)
			if e != nil {
				return e
			}
			cfg, _, _ := image.DecodeConfig(bytes.NewReader(data))
			check = target.measure(cfg.Width, cfg.Height, item.ImageMetadata)
			return nil
		})
		cancel()
		if err == nil {
			var saved []string
			if err = checkOutputs([]string{path}, args.force); err == nil {
				saved, err = saveImages([][]byte{data}, []string{path})
			}
			if err == nil {
				checks = append(checks, check)
				images = append(images, data)
				outputs = append(outputs, saved...)
			}
		}
		if err != nil {
			if len(images) == 0 {
				return nil, err
			}
			break
		}
	}
	result := spec.result(images, outputs)
	result["channel"] = "codex"
	result["target"], result["checks"] = target, checks
	// The historical field measures the long edge, never the model's quality.
	result["resolution_band"] = result["actual_quality"]
	if err != nil {
		result["partial"] = true
		warning, _ := result["warning"].(string)
		result["warning"] = fmt.Sprintf("已保存 %d/%d 张，后续任务已停止。%s。%s", len(outputs), len(paths), err, warning)
	}
	return result, nil
}

func codexAnalyze(ctx context.Context, opt reverseOptions, refs []string) (*reverseResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	var result reverseResult
	err := withCodex(ctx, true, func(c *codexClient, dir string) error {
		item, e := c.turn(dir, "只分析随附图片，不调用任何生成工具。只输出包含 prompt 和 analysis 两个非空字符串的 JSON 对象。", reverseInstruction(opt), refs, true)
		if e != nil {
			return e
		}
		if json.Unmarshal([]byte(item.Text), &result) != nil || strings.TrimSpace(result.Prompt) == "" || strings.TrimSpace(result.Analysis) == "" {
			return errors.New("Codex 没有返回完整的反推提示词和详细分析")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}
