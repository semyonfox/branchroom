// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestReleaseFilePlatform(t *testing.T) {
	for _, test := range []struct{ name, platform, arch, format string }{
		{"harbour-linux-amd64.tar.gz", "Linux", "x64", "TAR.GZ"},
		{"harbour-Windows-x86_64.zip", "Windows", "x64", "ZIP"},
		{"harbour-win-arm64.exe", "Windows", "ARM64", "EXE"},
		{"harbour-darwin-aarch64.tar.gz", "macOS", "Apple silicon", "TAR.GZ"},
		{"harbour-macos-amd64.zip", "macOS", "Intel", "ZIP"},
		{"harbour-mac.zip", "macOS", "", "ZIP"},
		{"harbour-linux", "Linux", "", ""},
		{"harbour-v1.2-linux-arm64", "Linux", "ARM64", ""},
		{"harbour-x64.msi", "Windows", "x64", "MSI"},
		{"harbour-universal.dmg", "macOS", "Universal", "DMG"},
		{"Harbour.AppImage", "Linux", "", "AppImage"},
		{"harbour_2.1_amd64.deb", "Linux", "x64", "DEB"},
		{"harbour.apk", "Android", "", "APK"},
		{"checksums.txt", "", "", ""},
		{"harbour-linux-amd64.sha256", "", "", ""},
		{"harbour-win-arm64.exe.asc", "", "", ""},
		{"harbour-linux-debug-amd64.zip", "", "", ""},
		{"darwinner.zip", "", "", ""},
		{"harbour-linux-source.zip", "", "", ""},
		{"windows-setup-guide.pdf", "", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			platform, arch, format := releaseFilePlatform(test.name)
			assert.Equal(t, test.platform, platform)
			assert.Equal(t, test.arch, arch)
			assert.Equal(t, test.format, format)
		})
	}
}
