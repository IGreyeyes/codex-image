package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

func executableName() string {
	name := "bin/codex-image-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

func installedRoot() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	codex := os.Getenv("CODEX_HOME")
	if codex == "" {
		codex = filepath.Join(home, ".codex")
	}
	for _, base := range []string{codex, filepath.Join(home, ".agents")} {
		root := filepath.Join(base, "skills", "codex-image")
		resolved, e := filepath.EvalSymlinks(root)
		if e == nil && resolved == root && filepath.Join(root, executableName()) == filepath.Clean(exe) {
			return root, nil
		}
	}
	return "", errors.New("请从已安装的 codex-image 技能目录更新。源码目录、链接目录和解压预览目录不会被覆盖。")
}

func managedPath(name string) bool {
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:\x00") || !filepath.IsLocal(filepath.FromSlash(name)) {
		return false
	}
	if strings.Contains(name, "/") {
		dir, file, _ := strings.Cut(name, "/")
		return !strings.Contains(file, "/") && (dir == "agents" || dir == "src" || dir == "bin" || dir == "references")
	}
	return name == "SKILL.md" || name == "manifest.json" || strings.HasPrefix(name, "LICENSE-") || strings.HasSuffix(name, ".cmd") || strings.HasSuffix(name, ".command")
}

// Only the skill subtree is installed. No installer or shell script from the ZIP is invoked.
func unpackSkill(data []byte, stage string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return errors.New("无法读取发行包 ZIP")
	}
	const prefix = "skills/codex-image/"
	remaining := int64(archiveLimit * 2)
	for _, item := range zr.File {
		if !strings.HasPrefix(item.Name, prefix) || item.FileInfo().IsDir() {
			continue
		}
		name := strings.TrimPrefix(item.Name, prefix)
		if !managedPath(name) || !item.Mode().IsRegular() || item.UncompressedSize64 > uint64(remaining) {
			return errors.New("发行包路径、类型或大小无效")
		}
		path := filepath.Join(stage, filepath.FromSlash(name))
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		src, err := item.Open()
		if err != nil {
			return err
		}
		mode := os.FileMode(0644)
		if strings.HasPrefix(name, "bin/") || strings.HasSuffix(name, ".command") {
			mode = 0755
		}
		dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			src.Close()
			return err
		}
		n, copyErr := io.Copy(dst, io.LimitReader(src, remaining+1))
		src.Close()
		closeErr := dst.Close()
		remaining -= n
		if copyErr != nil || closeErr != nil || remaining < 0 {
			return errors.New("安装包解压不完整")
		}
	}
	return nil
}

type fileList map[string]string

func checkFiles(root, want string) (fileList, error) {
	var files fileList
	data, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil || json.Unmarshal(data, &files) != nil || len(files) == 0 {
		return nil, errors.New("缺少有效文件清单 manifest.json")
	}
	for _, key := range []string{"SKILL.md", "agents/openai.yaml", "src/version.txt", executableName()} {
		if files[key] == "" {
			return nil, fmt.Errorf("缺少必要文件 %s", key)
		}
	}
	for name, digest := range files {
		if !managedPath(name) || name == "manifest.json" {
			return nil, errors.New("文件清单包含无效路径")
		}
		target := filepath.Join(root, name)
		item, e := os.Lstat(target)
		if e != nil || !item.Mode().IsRegular() {
			return nil, fmt.Errorf("文件不存在或类型异常 %s", name)
		}
		if strings.Contains(name, "/") {
			dir, e := os.Lstat(filepath.Dir(target))
			if e != nil || !dir.IsDir() {
				return nil, fmt.Errorf("不能更新链接目录 %s", name)
			}
		}
		contents, e := os.ReadFile(target)
		if e != nil || fmt.Sprintf("%x", sha256.Sum256(contents)) != digest {
			return nil, fmt.Errorf("文件与发布清单不符 %s", name)
		}
		if name == "src/version.txt" && strings.TrimSpace(string(contents)) != want {
			return nil, errors.New("版本不一致，请重新打开面板")
		}
	}
	files["manifest.json"] = fmt.Sprintf("%x", sha256.Sum256(data))
	return files, nil
}

func verifyProgram(root, want string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(root, executableName()), "version")
	detach(cmd)
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "v"+want {
		return errors.New("新版程序启动或版本自检失败")
	}
	return nil
}

func applyArchive(root, next string, data []byte, probe func(string, string) error) (string, error) {
	work := filepath.Join(filepath.Dir(filepath.Dir(root)), "codex-image-updates")
	if err := os.MkdirAll(work, 0700); err != nil {
		return "", err
	}
	lock := filepath.Join(work, "updating")
	if err := os.Mkdir(lock, 0700); err != nil {
		return "", fmt.Errorf("其他更新正在进行或目录不可写，请检查 %s", lock)
	}
	defer os.Remove(lock)
	old, err := checkFiles(root, version)
	if err != nil {
		return "", fmt.Errorf("已保留本地文件，请先核对本地改动。%w", err)
	}
	stage, err := os.MkdirTemp(work, "stage-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err = unpackSkill(data, stage); err != nil {
		return "", err
	}
	fresh, err := checkFiles(stage, next)
	if err != nil {
		return "", err
	}
	if err = probe(stage, next); err != nil {
		return "", err
	}
	var names []string
	for name := range old {
		names = append(names, name)
	}
	for name := range fresh {
		if old[name] != "" {
			continue
		}
		path := filepath.Join(root, name)
		if _, e := os.Lstat(path); !os.IsNotExist(e) {
			return "", fmt.Errorf("本地已存在同名文件，未覆盖 %s", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	backup, err := os.MkdirTemp(work, "backup-v"+version+"-")
	if err != nil {
		return "", err
	}
	// Windows won't rename a directory containing a running image. Moving
	// individual files also keeps unrelated user additions in place.
	move := func(from, to, name string) error {
		dest := filepath.Join(to, name)
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		dir, err := os.Lstat(filepath.Dir(dest))
		if err != nil || !dir.IsDir() {
			return errors.New("目标目录不可写或为链接")
		}
		return os.Rename(filepath.Join(from, name), dest)
	}
	var saved, placed []string
	rollback := func(cause error) (string, error) {
		var failure error
		for _, name := range placed {
			if e := move(root, stage, name); e != nil {
				failure = e
			}
		}
		for _, name := range saved {
			if e := move(backup, root, name); e != nil {
				failure = e
			}
		}
		if _, e := checkFiles(root, version); e != nil {
			failure = e
		}
		if failure != nil {
			return "", fmt.Errorf("更新失败，回滚未完成。请检查 %s 和 %s，原因 %v / %v", root, backup, cause, failure)
		}
		os.RemoveAll(backup)
		return "", fmt.Errorf("更新失败，已恢复 v%s。%w", version, cause)
	}
	for _, name := range names {
		if old[name] != "" {
			if err := move(root, backup, name); err != nil {
				return rollback(err)
			}
			saved = append(saved, name)
		}
		if fresh[name] != "" {
			if err := move(stage, root, name); err != nil {
				return rollback(err)
			}
			placed = append(placed, name)
		}
	}
	if _, err = checkFiles(root, next); err != nil {
		return rollback(err)
	}
	if err = probe(root, next); err != nil {
		return rollback(err)
	}
	return backup, nil
}
