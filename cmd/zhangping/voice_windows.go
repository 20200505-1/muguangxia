//go:build windows

package main

import "syscall"

var (
	user32Keybd    = syscall.NewLazyDLL("user32.dll")
	procKeybdEvent = user32Keybd.NewProc("keybd_event")
)

// windowsDictation opens the system's own dictation (Win+H). Speech to text
// stays Microsoft's: the words go into whichever field has the focus, in the
// language the system is set to, and there is no service of ours to sign up
// for. Phones and TV boxes will each get their own voice entry later.
func windowsDictation() {
	const (
		vkWin      = 0x5B
		vkH        = 0x48
		keyEventUp = 0x0002
	)
	procKeybdEvent.Call(vkWin, 0, 0, 0)
	procKeybdEvent.Call(vkH, 0, 0, 0)
	procKeybdEvent.Call(vkH, 0, keyEventUp, 0)
	procKeybdEvent.Call(vkWin, 0, keyEventUp, 0)
}
