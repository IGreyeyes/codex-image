package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// The sandbox can inherit the desktop user's environment. Ask Windows for
// the effective account before considering USERNAME as a fallback.
func windowsSandboxAccount() bool {
	var buf [512]uint16
	n := uint32(len(buf))
	if syscall.GetUserNameEx(syscall.NameSamCompatible, &buf[0], &n) == nil {
		return isSandboxAccount(syscall.UTF16ToString(buf[:]))
	}
	return isSandboxAccount(os.Getenv("USERNAME"))
}

func isSandboxAccount(name string) bool {
	name = name[strings.LastIndexByte(name, '\\')+1:]
	return strings.EqualFold(name, "CodexSandboxOffline") || strings.EqualFold(name, "CodexSandboxOnline")
}

type dataBlob struct {
	Size uint32
	Data *byte
}

var (
	crypt32       = syscall.NewLazyDLL("crypt32.dll")
	protectData   = crypt32.NewProc("CryptProtectData")
	unprotectData = crypt32.NewProc("CryptUnprotectData")
	kernel32      = syscall.NewLazyDLL("kernel32.dll")
	localFree     = kernel32.NewProc("LocalFree")
	moveFileEx    = kernel32.NewProc("MoveFileExW")
)

func dpapi(data []byte, decrypt bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty credential")
	}
	in := dataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out dataBlob
	proc := protectData
	if decrypt {
		proc = unprotectData
	}
	// CRYPTPROTECT_UI_FORBIDDEN; user-scoped encryption (no LOCAL_MACHINE flag).
	ok, _, callErr := proc.Call(uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 1, uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(data)
	if ok == 0 {
		code, _ := callErr.(syscall.Errno)
		return nil, dpapiError(decrypt, code)
	}
	defer localFree.Call(uintptr(unsafe.Pointer(out.Data)))
	if out.Size == 0 || out.Size > 64*1024 {
		return nil, errors.New("invalid credential data")
	}
	view := unsafe.Slice(out.Data, int(out.Size))
	result := append([]byte(nil), view...)
	clear(view)
	return result, nil
}

func dpapiError(decrypt bool, code syscall.Errno) error {
	if decrypt {
		return keyAccessError(fmt.Sprintf("Windows 无法解密 API 密钥（DPAPI 0x%08X）。请用保存密钥的 Windows 账户打开生图面板。若已更换账户，请在新账户下重新配置。", uint32(code)))
	}
	return keyAccessError(fmt.Sprintf("Windows 无法加密 API 密钥（DPAPI 0x%08X），原配置未更改。请在文件资源管理器中双击「配置图片服务.cmd」重试。", uint32(code)))
}

func (platformVault) Seal(key string) (storedSecret, error) {
	input := []byte(key)
	defer clear(input)
	data, err := dpapi(input, false)
	if err != nil {
		return storedSecret{}, err
	}
	// Verify the new blob before replacing a working configuration.
	plain, err := dpapi(data, true)
	if err != nil {
		return storedSecret{}, fmt.Errorf("保存前的回读校验失败，原配置未更改。%w", err)
	}
	defer clear(plain)
	if !bytes.Equal(plain, input) {
		return storedSecret{}, errors.New("Windows 密钥回读校验失败，原配置未更改")
	}
	return storedSecret{Kind: "windows-dpapi", Data: base64.StdEncoding.EncodeToString(data)}, nil
}
func (platformVault) Open(secret storedSecret) (string, error) {
	if secret.Kind != "windows-dpapi" {
		return "", errors.New("unsupported credential storage")
	}
	data, err := base64.StdEncoding.DecodeString(secret.Data)
	if err != nil {
		return "", errors.New("invalid encrypted credential")
	}
	plain, err := dpapi(data, true)
	defer clear(plain)
	return string(plain), err
}
func (platformVault) Delete(storedSecret) {}

func replaceConfig(from, to string) error {
	fromPtr, err := syscall.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	toPtr, err := syscall.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	ok, _, callErr := moveFileEx.Call(uintptr(unsafe.Pointer(fromPtr)), uintptr(unsafe.Pointer(toPtr)), 1|8)
	if ok == 0 {
		return callErr
	}
	return nil
}

func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x00000200 | 0x00000008}
}
func openBrowser(address string) error {
	cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", address)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
