//go:build !windows

package main

// bootstrapInstall only does something on Windows, where the app ships as a
// portable folder next to its resources.
func bootstrapInstall() {}
