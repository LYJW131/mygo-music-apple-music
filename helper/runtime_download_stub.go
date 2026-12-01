//go:build !((darwin && arm64) || (linux && amd64) || (windows && amd64))

package main

func nativeRuntimeDownloadSupported() bool {
	return false
}
