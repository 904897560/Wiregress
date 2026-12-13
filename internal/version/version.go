// Package version 保存构建时注入的版本信息。
//
// 通过 -ldflags 注入：
//
//	-X wiregress/internal/version.Version=0.1.0 -X wiregress/internal/version.Commit=abc1234
package version

var (
	// Version 是语义化版本号，未注入时为 "dev"。
	Version = "dev"
	// Commit 是短 commit hash，可以为空。
	Commit = ""
)

// String 返回 "0.1.0 (abc1234)"；没有 Commit 时只返回版本号。
func String() string {
	if Commit == "" {
		return Version
	}
	return Version + " (" + Commit + ")"
}
