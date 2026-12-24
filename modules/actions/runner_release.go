// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

// RunnerRelease pins the upstream runner the setup commands install, update the hashes from the release's checksums.txt and Docker Hub together with the version
var RunnerRelease = struct {
	Version     string
	BinaryURL   string            // %s is the architecture
	BinarySHA   map[string]string // by architecture
	Image       string
	ImageDigest string
}{
	Version:   "6.2.1",
	BinaryURL: "https://dl.gitea.com/gitea-runner/6.2.1/gitea-runner-6.2.1-linux-%s",
	BinarySHA: map[string]string{
		"amd64": "86e379c4b012f747c764a1e675e53dde6f6b9cccd728d570296f30287b71064e",
		"arm64": "d3da600a01553fb0cd26b9ff78768e7bf0d25e546d91a2c00a26964bf0b4a757",
	},
	Image:       "gitea/runner:6.2.1-dind",
	ImageDigest: "sha256:c0013a9150abbd83acbf86abc748b9d226d09671b2e4f8a4dd4f9f64f527cd7c",
}
