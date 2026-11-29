//go:build !android

package main

// runPlatform runs the subcommands only some platforms have.
func runPlatform(string, []string) bool { return false }
