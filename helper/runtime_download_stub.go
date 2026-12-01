//go:build !((darwin && arm64) || (linux && amd64) || (windows && amd64))

package main

import "context"

func nativeRuntimeDownloadSupported() bool {
	return false
}

func nativeRuntimeInstalled(dataDir, pluginDir string) bool {
	return false
}

func invalidateStaleNativeRuntimeCache(dataDir string) bool {
	return false
}

func hasLocalWrapperAccounts(dataDir string) bool {
	return false
}

func hasRejectedBundledNativeRuntime(pluginDir string) bool {
	return false
}

func upgradeCachedNativeRuntime(ctx context.Context, dataDir string) error {
	return nil
}
