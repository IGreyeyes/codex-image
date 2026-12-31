package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Keep the user's API configuration (including OS keychain entries) intact.
// Installs predating channel selection continue using API mode.
func (s *configStore) channel() (string, error) {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(s.path), "channel.txt"))
	if os.IsNotExist(err) {
		return "api", nil
	}
	ch := strings.TrimSpace(string(b))
	if err != nil || ch != "api" && ch != "codex" {
		return "", errors.New("无法确认图片服务，请在配置页重新选择。未提交请求")
	}
	return ch, nil
}

func (s *configStore) setChannel(ch string) error {
	if ch != "api" && ch != "codex" {
		return errors.New("请选择 Codex 账号或 API 服务")
	}
	if err := writeLocal(filepath.Join(filepath.Dir(s.path), "channel.txt"), []byte(ch+"\n"), 0600); err != nil {
		return errors.New("未能保存通道选择，请检查用户配置目录权限")
	}
	return nil
}

func (s *configStore) active(requireKey bool) (settings, error) {
	ch, err := s.channel()
	if err != nil {
		return settings{}, err
	}
	if ch == "codex" {
		return settings{Source: "codex"}, nil
	}
	return s.Resolve(requireKey)
}

// Old pages must be reopened after a channel switch, even when the previous
// credentials are still on disk. Check before looking up any API key.
func (s *configurationServer) panelService(service string) (settings, error) {
	ch, err := s.store.channel()
	if err != nil {
		return settings{}, err
	}
	if ch != s.panel.start.channelName() || (ch == "codex") != (service == "codex") {
		return settings{}, errors.New("服务已切换，请重新打开面板")
	}
	if ch == "codex" {
		return settings{Source: ch}, nil
	}
	cfg, err := s.store.Resolve(true)
	if err != nil {
		return settings{}, err
	}
	if cfg.APIURL != service {
		return settings{}, errors.New("服务已切换，请刷新模型后再生成")
	}
	return cfg, nil
}

func (p panelLaunch) channelName() string {
	if p.Channel == "codex" {
		return "codex"
	}
	return "api"
}
