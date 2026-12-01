//go:build !((darwin && arm64) || (linux && amd64) || (windows && amd64))

package main

import "log"

func runSignInWindow(loginURL, lang, appearance, dataDir, pluginDir string) int {
	log.Print("built-in sign-in window is not supported on this platform")
	return 1
}
