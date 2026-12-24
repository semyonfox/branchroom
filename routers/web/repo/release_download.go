// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"path"
	"regexp"
	"strings"

	repo_model "gitea.dev/models/repo"
)

type releaseDownloadGroup struct {
	Platform string
	Files    []releaseDownload
}

type releaseDownload struct {
	*repo_model.Attachment
	Arch   string
	Format string
}

func groupReleaseDownloads(attachments []*repo_model.Attachment, includeOther bool) []releaseDownloadGroup {
	files := make(map[string][]releaseDownload)
	for _, att := range attachments {
		platform, arch, format := releaseFilePlatform(att.Name)
		if platform != "" || includeOther {
			files[platform] = append(files[platform], releaseDownload{att, arch, format})
		}
	}
	var groups []releaseDownloadGroup
	for _, platform := range []string{"Windows", "macOS", "Linux", "Android", ""} {
		if len(files[platform]) > 0 {
			groups = append(groups, releaseDownloadGroup{platform, files[platform]})
		}
	}
	return groups
}

var releaseFileToken = regexp.MustCompile(`[^a-z0-9]+`)

// only suggest recognisable builds. The release page keeps every other file under its original name
func releaseFilePlatform(name string) (platform, arch, format string) {
	lower := strings.ToLower(name)
	tokens := releaseFileToken.Split(lower, -1)
	for i, token := range tokens {
		switch token {
		case "src", "source", "sources", "debug", "symbols", "pdb", "sbom", "sha256", "sha512", "checksums", "checksum", "sig", "asc":
			return "", "", ""
		case "linux":
			platform = "Linux"
		case "windows", "win", "win32", "win64":
			platform = "Windows"
		case "darwin", "macos", "mac", "osx":
			platform = "macOS"
		case "android":
			platform = "Android"
		case "amd64", "x64":
			arch = "x64"
		case "x86", "i386", "386":
			arch = "x86"
			if token == "x86" && i+1 < len(tokens) && tokens[i+1] == "64" {
				arch = "x64"
			}
		case "arm64", "aarch64":
			arch = "ARM64"
		case "armv7", "armv7l":
			arch = "ARMv7"
		case "universal", "universal2":
			arch = "Universal"
		}
	}

	ext := path.Ext(lower)
	format = strings.ToUpper(strings.TrimPrefix(ext, "."))
	switch ext {
	case ".exe", ".msi", ".msix", ".msixbundle":
		platform = "Windows"
	case ".dmg":
		platform = "macOS"
	case ".appimage":
		platform, format = "Linux", "AppImage"
	case ".deb", ".rpm", ".flatpak", ".snap":
		platform = "Linux"
	case ".apk":
		platform = "Android"
	case ".gz", ".xz", ".bz2", ".zst":
		if !strings.HasSuffix(lower, ".tar"+ext) {
			return "", "", ""
		}
		format = "TAR." + format
	case ".zip", ".tgz", ".tar", ".7z", ".pkg":
		// the platform must be present in the filename
	default:
		// bare executables often end in their platform or architecture, e.g. tool-v1.2-linux-amd64
		switch tokens[len(tokens)-1] {
		case "linux", "mac", "macos", "darwin", "amd64", "x64", "x86", "64", "386", "i386", "arm64", "aarch64", "armv7", "armv7l", "universal", "universal2":
			format = ""
		default:
			return "", "", ""
		}
	}
	if platform == "" {
		return "", "", ""
	}
	if platform == "macOS" {
		switch arch {
		case "x64", "x86":
			arch = "Intel"
		case "ARM64":
			arch = "Apple silicon"
		}
	}
	return platform, arch, format
}
