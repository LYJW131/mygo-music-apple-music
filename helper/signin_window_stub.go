//go:build !(darwin || linux || windows)

package main

import "log"

func signInWindowSupported() bool { return false }

func runSignInWindow(loginURL, lang, appearance string) int {
	log.Print("built-in sign-in window is not supported on this platform")
	return 1
}
