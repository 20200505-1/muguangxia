//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

// openInAsterLink hands a link to 文析助手 (AsterLink), which opens its
// "新建下载" dialog with the link filled in. An empty link only starts the app.
func openInAsterLink(link string) error {
	exe, err := asterLinkExe()
	if err != nil {
		return err
	}
	var args []string
	if link != "" {
		args = append(args, "--open", link)
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		return errors.New("启动文析助手失败：" + err.Error())
	}
	return nil
}

// asterLinkExe finds the installed app from the wenxi:// handler the app
// registers, then from PATH.
func asterLinkExe() (string, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Classes\wenxi\shell\open\command`, registry.QUERY_VALUE)
	if err == nil {
		defer key.Close()
		if command, _, err := key.GetStringValue(""); err == nil {
			if exe := commandExe(command); exe != "" {
				if _, statErr := os.Stat(exe); statErr == nil {
					return exe, nil
				}
			}
		}
	}
	if exe, err := exec.LookPath("asterlink.exe"); err == nil {
		return exe, nil
	}
	return "", errors.New("没有找到文析助手：请先安装（它会注册 wenxi:// 协议）")
}

// commandExe returns the quoted program of a registered shell command, as
// `"D:\Software\AsterLink\asterlink.exe" --open "%1"` has.
func commandExe(command string) string {
	command = strings.TrimSpace(command)
	if command == "" {
		return ""
	}
	if strings.HasPrefix(command, `"`) {
		if end := strings.Index(command[1:], `"`); end >= 0 {
			return command[1 : end+1]
		}
	}
	if fields := strings.Fields(command); len(fields) > 0 {
		return fields[0]
	}
	return ""
}
