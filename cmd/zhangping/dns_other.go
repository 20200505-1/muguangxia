//go:build !windows

package main

import "errors"

// Changing the system DNS is a Windows feature of the 网站 page.

func isElevated() bool { return false }

func dnsLooksApplied() bool { return false }

func applySystemDNS() error { return errors.New("仅支持 Windows") }

func resetSystemDNS() error { return errors.New("仅支持 Windows") }

func relaunchElevated(args ...string) error { return errors.New("仅支持 Windows") }

func handleDNSCommand() bool { return false }
