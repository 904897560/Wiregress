//go:build !windows

package platform

import "errors"

// 非 Windows 平台允许明文存储，仅用于开发和测试。
func protect(data []byte) ([]byte, string, error) {
	return data, prefixPlain, nil
}

func unprotectDPAPI([]byte) ([]byte, error) {
	return nil, errors.New("DPAPI 数据只能在 Windows 上解密")
}
