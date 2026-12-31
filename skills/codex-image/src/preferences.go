package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

//go:embed preferences.html
var preferencesHTML string

func writeLocal(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".codex-image-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return replaceConfig(f.Name(), path)
}

const beginRule = "<!-- codex-image:begin -->"
const endRule = "<!-- codex-image:end -->"

var prefRules = map[string]string{
	"direct": "当我明确要求生成或编辑图片时，优先使用 $codex-image 直接生图或改图。只继承面板已保存的生图模型，尺寸、比例和画质自动，默认 1 张，透明背景关闭。以我当次明确指定的工具、方式和参数为准。",
	"panel":  "当我明确要求生成或编辑图片时，优先使用 $codex-image 打开生图面板，预填提示词，等我点击生成。以我当次明确指定的工具、方式和参数为准。",
}

func instructionPath() (string, error) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(dir, ".codex")
	}
	override := filepath.Join(home, "AGENTS.override.md")
	data, err := os.ReadFile(override)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if len(bytes.TrimSpace(data)) != 0 {
		return override, nil
	}
	return filepath.Join(home, "AGENTS.md"), nil
}

// Only change the exact marked text we own. Preserve other content, including
// original line endings and an absent final newline when removing the rule.
func ruleText(mode, nl string) string {
	if prefRules[mode] == "" {
		return ""
	}
	return nl + nl + beginRule + nl + prefRules[mode] + nl + endRule + nl
}
func readRule(path string) (string, string, os.FileMode, error) {
	mode := os.FileMode(0600)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", "", mode, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return "", "", mode, errors.New("请检查全局规则文件类型与权限")
	}
	data, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", "", mode, errors.New("请检查全局规则文件，需为 UTF-8 文本")
	}
	text := string(data)
	if !strings.Contains(text, beginRule) && !strings.Contains(text, endRule) {
		return text, "", info.Mode().Perm(), nil
	}
	for name := range prefRules {
		for _, nl := range []string{"\n", "\r\n"} {
			if strings.Contains(text, ruleText(name, nl)) && strings.Count(text, beginRule) == 1 && strings.Count(text, endRule) == 1 {
				return strings.Replace(text, ruleText(name, nl), "", 1), name, info.Mode().Perm(), nil
			}
		}
	}
	return "", "", mode, errors.New("Codex Image 规则已被手动修改，已保留原文件。请手动核对标记区段。")
}

func (s *configurationServer) preferences(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := instructionPath()
	if err != nil {
		panelError(w, 500, "无法定位全局指令文件")
		return
	}
	original, current, mode, err := readRule(path)
	if err != nil {
		panelError(w, 409, err.Error())
		return
	}
	marker := filepath.Join(filepath.Dir(s.store.path), "onboarding")
	if r.Method == "POST" {
		var choice struct{ Mode, Path string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&choice) != nil || choice.Path != path || (choice.Mode != "skip" && choice.Mode != "default" && prefRules[choice.Mode] == "") {
			panelError(w, 400, "请选择有效的偏好或刷新页面")
			return
		}
		if choice.Mode != "skip" {
			if choice.Mode == "default" {
				choice.Mode = ""
			}
			if current != choice.Mode {
				nl := "\n"
				if strings.Contains(original, "\r\n") {
					nl = "\r\n"
				}
				if writeLocal(path, []byte(original+ruleText(choice.Mode, nl)), mode) != nil {
					panelError(w, 500, "全局偏好未写入，请检查文件权限")
					return
				}
				current = choice.Mode
			}
		}
		if writeLocal(marker, []byte("seen\n"), 0600) != nil {
			panelError(w, 500, "无法记录首次引导状态，请重新打开检查偏好")
			return
		}
	}
	_, err = os.Stat(marker)
	writeConfigJSON(w, 200, map[string]any{"first": os.IsNotExist(err) && current == "", "mode": current, "path": path, "rules": prefRules})
}
