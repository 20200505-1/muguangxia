//go:build !windows

package main

// windowsDictation has no counterpart off Windows yet; the voice button then
// does nothing but keep the toolbar's shape.
func windowsDictation() {}
