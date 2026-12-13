package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// 旧版（项目名为 wgproxy 时）使用的标识，仅用于迁移。
const (
	legacyAppDir   = "wgproxy"
	legacyRunValue = "wgproxy"
)

// MigrateResult 描述配置迁移的结果。
type MigrateResult struct {
	ConfigCopied bool   // 是否复制了旧配置
	From, To     string // 复制的源和目标 config.json 路径
}

// MigrateLegacy 在新数据目录 newDir 里没有 config.json、而同级的旧目录 wgproxy 里有时，
// 把旧 config.json 复制过来。DPAPI 数据属于同一用户，可直接使用。不会删除旧目录。
func MigrateLegacy(newDir string) (MigrateResult, error) {
	return migrateConfig(filepath.Join(filepath.Dir(newDir), legacyAppDir), newDir)
}

func migrateConfig(oldDir, newDir string) (MigrateResult, error) {
	var res MigrateResult
	newCfg := filepath.Join(newDir, "config.json")
	oldCfg := filepath.Join(oldDir, "config.json")
	if _, err := os.Stat(newCfg); err == nil {
		return res, nil // 新配置已存在，不覆盖
	} else if !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	data, err := os.ReadFile(oldCfg)
	if errors.Is(err, os.ErrNotExist) {
		return res, nil // 没有旧配置
	}
	if err != nil {
		return res, err
	}
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		return res, err
	}
	// 先写临时文件再改名，避免中途失败留下半个 config.json。
	tmp, err := os.CreateTemp(newDir, "config-migrate-*.tmp")
	if err != nil {
		return res, err
	}
	tmpName := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmpName)
		return res, err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		os.Remove(tmpName)
		return res, err
	}
	if err := os.Rename(tmpName, newCfg); err != nil {
		os.Remove(tmpName)
		return res, err
	}
	res.ConfigCopied, res.From, res.To = true, oldCfg, newCfg
	return res, nil
}

// runStore 抽象 HKCU\...\Run 的读写，便于不依赖注册表测试迁移逻辑。
type runStore interface {
	Get(name string) (string, bool, error)
	Set(name, value string) error
	Delete(name string) error
}

// migrateRunValue 删除旧的 wgproxy 自启值；如果旧值存在（用户开启过自启），
// 就以新值名写入指向 exe 的命令。返回是否发生了改动。
func migrateRunValue(s runStore, newName, exe string) (bool, error) {
	_, had, err := s.Get(legacyRunValue)
	if err != nil {
		return false, err
	}
	if !had {
		return false, nil
	}
	if err := s.Set(newName, `"`+exe+`"`); err != nil {
		return false, fmt.Errorf("写入新自启项: %w", err)
	}
	if err := s.Delete(legacyRunValue); err != nil {
		return false, fmt.Errorf("删除旧自启项: %w", err)
	}
	return true, nil
}
