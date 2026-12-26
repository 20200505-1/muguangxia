//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The site loads faster on Ali/Tencent DNS than on the router's (their TTL is
// 300s instead of 1s). Changing the system DNS needs administrator rights, so
// the 网站 page asks inside the app and then starts this same executable with
// "runas": Windows shows its own UAC prompt, and the helper below does the work
// without a console.

const (
	dnsPrimary   = "223.5.5.5"
	dnsSecondary = "119.29.29.29"
)

type dnsResult struct {
	OK  bool      `json:"ok"`
	Err string    `json:"err,omitempty"`
	At  time.Time `json:"at"`
}

func isElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// dnsLooksApplied reports whether the system already uses one of our resolvers,
// so the 网站 page does not ask again after a restart. It reads the registry
// instead of running netsh: spawning netsh during startup blocked the first
// frame for seconds.
func dnsLooksApplied() bool {
	const interfaces = `SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces`
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, interfaces, registry.READ)
	if err != nil {
		return false
	}
	defer key.Close()
	names, err := key.ReadSubKeyNames(-1)
	if err != nil {
		return false
	}
	for _, name := range names {
		sub, err := registry.OpenKey(key, name, registry.READ)
		if err != nil {
			continue
		}
		servers, _, err := sub.GetStringValue("NameServer")
		sub.Close()
		if err != nil {
			continue
		}
		if strings.Contains(servers, dnsPrimary) || strings.Contains(servers, dnsSecondary) {
			return true
		}
	}
	return false
}

func activeAdapterNames() ([]string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if len(iface.HardwareAddr) == 0 {
			continue // tunnel or pseudo adapter
		}
		names = append(names, iface.Name)
	}
	return names, nil
}

func runHidden(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %v（%s）", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func applySystemDNS() error {
	if !isElevated() {
		return fmt.Errorf("需要管理员权限")
	}
	adapters, err := activeAdapterNames()
	if err != nil {
		return err
	}
	if len(adapters) == 0 {
		return fmt.Errorf("没有找到可用网卡")
	}
	var failures []string
	for _, name := range adapters {
		quoted := `name="` + name + `"`
		if err := runHidden("netsh", "interface", "ipv4", "set", "dnsservers", quoted,
			"source=static", "address="+dnsPrimary, "register=primary", "validate=no"); err != nil {
			failures = append(failures, err.Error())
			continue
		}
		_ = runHidden("netsh", "interface", "ipv4", "add", "dnsservers", quoted,
			"address="+dnsSecondary, "index=2", "validate=no")
	}
	if len(failures) == len(adapters) {
		return fmt.Errorf("%s", strings.Join(failures, "；"))
	}
	_ = runHidden("ipconfig", "/flushdns")
	return nil
}

func resetSystemDNS() error {
	if !isElevated() {
		return fmt.Errorf("需要管理员权限")
	}
	adapters, err := activeAdapterNames()
	if err != nil {
		return err
	}
	var failures []string
	for _, name := range adapters {
		quoted := `name="` + name + `"`
		if err := runHidden("netsh", "interface", "ipv4", "set", "dnsservers", quoted, "source=dhcp"); err != nil {
			failures = append(failures, err.Error())
		}
	}
	if len(failures) > 0 && len(failures) == len(adapters) {
		return fmt.Errorf("%s", strings.Join(failures, "；"))
	}
	_ = runHidden("ipconfig", "/flushdns")
	return nil
}

// relaunchElevated starts this executable with administrator rights. Windows
// shows its UAC prompt; the helper window itself is hidden.
func relaunchElevated(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(exe)
	params, _ := syscall.UTF16PtrFromString(strings.Join(args, " "))
	shell32 := syscall.NewLazyDLL("shell32.dll")
	proc := shell32.NewProc("ShellExecuteW")
	result, _, callErr := proc.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), uintptr(unsafe.Pointer(params)), 0, 0)
	if result <= 32 {
		if callErr != nil && callErr.Error() != "The operation completed successfully." {
			return fmt.Errorf("提权失败：%v", callErr)
		}
		return fmt.Errorf("已取消管理员确认")
	}
	return nil
}

// handleDNSCommand runs the elevated helper and reports whether the process was
// only a DNS helper.
func handleDNSCommand() bool {
	apply, reset := false, false
	resultPath := ""
	for i, arg := range os.Args {
		switch arg {
		case "--apply-dns":
			apply = true
		case "--reset-dns":
			reset = true
		case "--result":
			if i+1 < len(os.Args) {
				resultPath = os.Args[i+1]
			}
		}
	}
	if !apply && !reset {
		return false
	}
	var err error
	if apply {
		err = applySystemDNS()
	} else {
		err = resetSystemDNS()
	}
	if resultPath != "" {
		payload := dnsResult{OK: err == nil, At: time.Now()}
		if err != nil {
			payload.Err = err.Error()
		}
		data, _ := json.Marshal(payload)
		_ = os.MkdirAll(filepath.Dir(resultPath), 0o755)
		_ = os.WriteFile(resultPath, data, 0o600)
	}
	return true
}
