package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"wiregress/internal/wgconf"
)

// SidecarName 是 exe 同目录下优先查找的配置文件名（不区分大小写）。
const SidecarName = "wiregress.conf"

// maxSidecarSize 是单个同目录配置文件的大小上限，防止误读大文件。
const maxSidecarSize = 1 << 20

// SkippedFile 记录一个被跳过的候选文件及原因。
type SkippedFile struct {
	Path   string
	Reason string
}

// SidecarResult 描述一次同目录配置导入的结果。
type SidecarResult struct {
	Path     string        // 使用的文件完整路径；没有有效文件时为空
	Skipped  []SkippedFile // 被跳过的候选文件
	Found    bool          // 找到了有效文件
	Imported bool          // 内容与上次记录的哈希不同，已写入 Settings（需调用方保存）
}

// ImportSidecar 在 exeDir 里查找 wiregress.conf（不区分大小写）；没有时按文件名排序，
// 用第一个能通过 wgconf.Parse 的 *.conf（不区分大小写，不递归）。
//
// 只要存在名为 wiregress.conf 的文件，就只看它：它无效时返回错误，不会退回到其他 .conf。
// 文件内容的 SHA-256 与 s.SidecarHash 不同时，把内容（去掉 BOM）写入 s.WGConfig 并更新
// s.SidecarHash，由调用方保存；哈希相同则不动 s。所有候选都无效时返回错误且 s 不变。
// 不删除、不修改配置文件。目录里没有任何 .conf 时返回零值结果和 nil。
func ImportSidecar(exeDir string, s *Settings) (SidecarResult, error) {
	var res SidecarResult
	entries, err := os.ReadDir(exeDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, nil
		}
		return res, fmt.Errorf("读取目录 %s 失败: %w", exeDir, err)
	}
	var primary, others []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		switch {
		case strings.EqualFold(name, SidecarName):
			primary = append(primary, name)
		case strings.EqualFold(filepath.Ext(name), ".conf"):
			others = append(others, name)
		}
	}
	byName := func(s []string) { // 不区分大小写排序，大小写不同的同名文件再按原名排序
		sort.Slice(s, func(i, j int) bool {
			a, b := strings.ToLower(s[i]), strings.ToLower(s[j])
			if a != b {
				return a < b
			}
			return s[i] < s[j]
		})
	}
	byName(primary)
	byName(others)
	candidates := others
	if len(primary) > 0 {
		candidates = primary
	}
	if len(candidates) == 0 {
		return res, nil
	}

	for _, name := range candidates {
		path := filepath.Join(exeDir, name)
		text, sum, err := readSidecar(path)
		if err != nil {
			res.Skipped = append(res.Skipped, SkippedFile{Path: path, Reason: err.Error()})
			continue
		}
		res.Path, res.Found = path, true
		if sum != s.SidecarHash {
			s.WGConfig, s.SidecarHash = text, sum
			res.Imported = true
		}
		return res, nil
	}

	parts := make([]string, 0, len(res.Skipped))
	for _, sk := range res.Skipped {
		parts = append(parts, filepath.Base(sk.Path)+": "+sk.Reason)
	}
	return res, fmt.Errorf("同目录没有有效的 WireGuard 配置文件（%s）", strings.Join(parts, "；"))
}

// readSidecar 读取并校验一个候选文件，返回去掉 BOM 的文本和原始内容的 SHA-256（hex）。
func readSidecar(path string) (text, sum string, err error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", "", err
	}
	if !fi.Mode().IsRegular() {
		return "", "", errors.New("不是普通文件")
	}
	if fi.Size() > maxSidecarSize {
		return "", "", fmt.Errorf("文件过大（%d 字节）", fi.Size())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	text = string(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}))
	if _, err := wgconf.Parse(text); err != nil {
		return "", "", err
	}
	h := sha256.Sum256(data)
	return text, hex.EncodeToString(h[:]), nil
}

// ExeDir 返回当前可执行文件所在目录（解析符号链接后）。
func ExeDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Dir(exe), nil
}
