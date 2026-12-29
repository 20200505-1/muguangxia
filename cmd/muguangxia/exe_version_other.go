//go:build !windows

package main

import "errors"

func validateReplacementProgram(string) (string, error) {
	return "", errors.New("替换程序文件仅支持 Windows")
}
