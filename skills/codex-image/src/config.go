package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

var errNotConfigured = errors.New("请运行 configure，选择 Codex 账号或配置 API 服务")

// Only explicitly sanitized vault errors may reach status or the browser.
type keyAccessError string

func (e keyAccessError) Error() string { return string(e) }

const errWindowsSandbox keyAccessError = "当前程序由 Codex 的独立沙盒账户运行，无法使用登录用户保存的密钥。请用登录 Windows 的账户运行。在技能目录双击「配置图片服务.cmd」可配置密钥，已配置请双击「打开生图面板.cmd」。"

type storedSecret struct {
	Kind string `json:"kind"`
	Data string `json:"data"`
}

type keyVault interface {
	Seal(string) (storedSecret, error)
	Open(storedSecret) (string, error)
	Delete(storedSecret)
}

type diskConfig struct {
	Version int          `json:"version"`
	APIURL  string       `json:"api_url"`
	Secret  storedSecret `json:"secret"`
}

type settings struct {
	APIURL  string
	APIKey  string
	Source  string
	Storage string
}

type configStore struct {
	path           string
	vault          keyVault
	windowsSandbox bool
}

func defaultConfigStore() (*configStore, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, errors.New("无法找到用户配置目录，请检查系统的用户目录设置")
	}
	return storeIn(dir), nil
}

// Upgrades keep their original config and Keychain service. Never copy a
// credential into the skill or load an old provider over a new configuration.
type platformVault struct{ service string }

func storeIn(dir string) *configStore {
	name := "codex-image"
	const legacy = "codex-image2"
	if _, err := os.Stat(filepath.Join(dir, name, "config.json")); os.IsNotExist(err) {
		if _, err := os.Stat(filepath.Join(dir, legacy, "config.json")); !os.IsNotExist(err) {
			name = legacy
		}
	}
	return &configStore{
		path:           filepath.Join(dir, name, "config.json"),
		vault:          platformVault{service: name},
		windowsSandbox: windowsSandboxAccount(),
	}
}

func randomID() string {
	var data [24]byte
	if _, err := rand.Read(data[:]); err != nil {
		panic("system random source unavailable")
	}
	return hex.EncodeToString(data[:])
}

// Keep address and key together: an existing local config never borrows an
// environment key, and a broken local config never silently changes providers.
func (s *configStore) Resolve(requireKey bool) (settings, error) {
	data, err := os.ReadFile(s.path)
	if requireKey && s.windowsSandbox && !os.IsNotExist(err) {
		return settings{Source: "windows-sandbox"}, errWindowsSandbox
	}
	if err == nil {
		var disk diskConfig
		if len(data) > 64*1024 || json.Unmarshal(data, &disk) != nil || disk.Version != 1 || disk.Secret.Data == "" {
			return settings{Source: "local"}, errors.New("本地配置损坏，请运行 configure 重新保存配置")
		}
		base, err := normalizeAPIBase(disk.APIURL)
		if err != nil {
			return settings{Source: "local"}, errors.New("本地 API 地址无效，请运行 configure 重新配置")
		}
		value := settings{APIURL: base, Source: "local", Storage: disk.Secret.Kind}
		if requireKey {
			key, err := s.vault.Open(disk.Secret)
			if msg, ok := err.(keyAccessError); ok {
				return value, msg
			}
			if err != nil || validateKey(key) != nil {
				return value, errors.New("无法读取已保存的密钥，请解锁系统凭据存储，或运行 configure 重新填写密钥")
			}
			value.APIKey = key
		}
		return value, nil
	}
	if !os.IsNotExist(err) {
		return settings{}, errors.New("无法读取本地配置，请检查用户配置目录的访问权限")
	}
	key := strings.TrimSpace(os.Getenv("CODEX_API_KEY"))
	base := strings.TrimSpace(os.Getenv("CODEX_API_URL"))
	// A complete environment-only configuration doesn't need DPAPI.
	if requireKey && s.windowsSandbox && (base == "" || key == "") {
		return settings{Source: "windows-sandbox"}, errWindowsSandbox
	}
	if base == "" {
		if key != "" {
			return settings{Source: "environment"}, errors.New("必须同时设置 CODEX_API_URL 和 CODEX_API_KEY，或运行 configure 保存完整配置")
		}
		if requireKey {
			return settings{Source: "none"}, errNotConfigured
		}
		return settings{Source: "none"}, nil
	}
	base, err = normalizeAPIBase(base)
	if err != nil {
		return settings{Source: "environment"}, err
	}
	value := settings{APIURL: base, APIKey: key, Source: "environment", Storage: "environment"}
	if key == "" {
		value.Source = "none"
		value.Storage = ""
		if requireKey {
			return value, errNotConfigured
		}
	} else if err := validateKey(key); err != nil {
		return value, err
	}
	return value, nil
}

func resolveSettings(requireKey bool) (settings, error) {
	store, err := defaultConfigStore()
	if err != nil {
		return settings{}, err
	}
	return store.active(requireKey)
}

func normalizeAPIBase(input string) (string, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return "", errors.New("请填写 API 地址")
	}
	if !strings.Contains(input, "://") {
		input = "https://" + input
	}
	u, err := url.Parse(input)
	if err != nil || u.Hostname() == "" || strings.ContainsAny(u.Host, " \t\r\n\\") {
		return "", errors.New("API 地址格式不正确，请填写服务商提供的网址")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("API 地址不能包含账号、密码、查询参数或 # 片段")
	}
	loopback := strings.EqualFold(u.Hostname(), "localhost")
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		loopback = ip.IsLoopback()
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return "", errors.New("API 地址需要使用 https://；本机调试地址可使用 http://")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	for _, suffix := range []string{"/images/generations", "/images/edits", "/responses", "/models", "/videos", "/video/generations"} {
		if strings.HasSuffix(u.Path, suffix) {
			u.Path = strings.TrimSuffix(u.Path, suffix)
			break
		}
	}
	if !strings.HasSuffix(u.Path, "/v1") {
		u.Path += "/v1"
	}
	u.RawPath = ""
	return u.String(), nil
}

func validateKey(key string) error {
	if key == "" {
		return errors.New("请填写 API 密钥")
	}
	if len(key) > 1024 {
		return errors.New("密钥过长，请确认粘贴的是 API Key")
	}
	for _, c := range key {
		if c <= 32 || c > 126 {
			return errors.New("密钥中含有空格、换行或非英文字符，请检查复制的内容")
		}
	}
	return nil
}

func (s *configStore) Save(base, key string) error {
	if s.windowsSandbox {
		return errWindowsSandbox
	}
	base, err := normalizeAPIBase(base)
	if err != nil {
		return err
	}
	key = strings.TrimSpace(key)
	if err := validateKey(key); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return errors.New("无法创建用户配置目录，请检查目录权限")
	}
	secret, err := s.vault.Seal(key)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			s.vault.Delete(secret)
		}
	}()
	data, _ := json.MarshalIndent(diskConfig{Version: 1, APIURL: base, Secret: secret}, "", "  ")
	file, err := os.CreateTemp(filepath.Dir(s.path), ".config-*")
	if err != nil {
		return errors.New("无法创建配置文件，请检查目录权限")
	}
	temp := file.Name()
	defer os.Remove(temp)
	err = file.Chmod(0600)
	if err == nil {
		_, err = file.Write(append(data, '\n'))
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return errors.New("无法写入配置文件，请检查磁盘空间和目录权限")
	}
	if err := replaceConfig(temp, s.path); err != nil {
		return errors.New("无法保存配置文件，请检查目录权限")
	}
	committed = true
	// Keychain references are immutable. Retaining older references avoids a
	// concurrent generation losing access after reading the previous config.
	return nil
}

func (s *configStore) Status() map[string]any {
	channel, err := s.channel()
	var result map[string]any
	switch {
	case err != nil:
		result = map[string]any{"version": "v" + version, "channel": "invalid", "configured": false, "message": err.Error()}
	case channel == "codex":
		result = map[string]any{"version": "v" + version, "configured": true, "channel": channel, "source": channel,
			"message": "已选择 Codex 账号，聊天使用当前会话的内置生图工具。运行 status --check 检查面板连接，不会生成图片。"}
	default:
		result = s.apiStatus()
	}
	// Also report the restriction when switching from account mode to API.
	if s.windowsSandbox {
		addWindowsKeyHint(result)
	}
	return result
}

func addWindowsKeyHint(result map[string]any) {
	dir := `%USERPROFILE%\.codex\skills\codex-image`
	if exe, err := os.Executable(); err == nil && filepath.Base(filepath.Dir(exe)) == "bin" {
		dir = filepath.Dir(filepath.Dir(exe))
	}
	result["requires_windows_user"] = true
	result["skill_dir"] = dir
}

func (s *configStore) apiStatus() map[string]any {
	value, err := s.Resolve(true)
	result := map[string]any{"channel": "api", "version": "v" + version, "configured": err == nil, "source": value.Source, "api_url": value.APIURL, "storage": value.Storage, "config_path": s.path}
	if err != nil {
		result["message"] = err.Error()
	}
	return result
}

func runStatus(argv []string) error {
	if len(argv) > 1 || len(argv) == 1 && argv[0] != "--check" {
		return fmt.Errorf("用法：status [--check]")
	}
	store, err := defaultConfigStore()
	if err != nil {
		return err
	}
	info := store.Status()
	if len(argv) == 1 && info["channel"] == "codex" {
		info["panel"] = checkCodex(context.Background())
	}
	printJSON(info)
	return nil
}
