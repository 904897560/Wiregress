//go:build !windows

package shell

import "errors"

type unsupportedSpawner struct{}

// NewSpawner 返回真实的 shell 启动器。ConPTY 只有 Windows 有，其他系统始终返回错误。
func NewSpawner() Spawner { return unsupportedSpawner{} }

func (unsupportedSpawner) Spawn(program, dir string, cols, rows int) (Process, error) {
	return nil, errors.New("仅支持 Windows")
}
