// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"

	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
)

// StarterWorkflow is a CI workflow suggested for a repository without workflows
type StarterWorkflow struct {
	Language string
	Path     string
	Content  string
}

const starterWorkflowHead = `name: CI

on:
  push:
  pull_request:

jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
`

// the default runner image has Node.js and Python but no Go, Rust or Java, so the steps install what they need
var starterWorkflowSteps = []struct {
	language string
	files    []string // the first file found picks the steps
	steps    string
}{
	{"Node.js", []string{"pnpm-lock.yaml"}, `      - uses: actions/setup-node@v4
        with:
          node-version: 24
      - run: corepack enable && pnpm install --frozen-lockfile
      - run: pnpm test
`},
	{"Node.js", []string{"package-lock.json"}, `      - uses: actions/setup-node@v4
        with:
          node-version: 24
      - run: npm ci
      - run: npm test
`},
	{"Node.js", []string{"package.json"}, `      - uses: actions/setup-node@v4
        with:
          node-version: 24
      - run: npm install
      - run: npm test
`},
	{"Go", []string{"go.mod"}, `      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - run: go test ./...
`},
	{"Rust", []string{"Cargo.toml"}, `      - uses: dtolnay/rust-toolchain@stable
      - run: cargo test
`},
	{"Python", []string{"requirements.txt"}, `      - uses: actions/setup-python@v5
        with:
          python-version: "3.13"
      - run: pip install -r requirements.txt pytest
      - run: pytest
`},
	{"Python", []string{"pyproject.toml", "setup.py"}, `      - uses: actions/setup-python@v5
        with:
          python-version: "3.13"
      - run: pip install . pytest
      - run: pytest
`},
	{"Java", []string{"gradlew"}, `      - uses: actions/setup-java@v4
        with:
          distribution: temurin
          java-version: 21
      - run: ./gradlew build
`},
	{"Java", []string{"build.gradle", "build.gradle.kts"}, `      - uses: actions/setup-java@v4
        with:
          distribution: temurin
          java-version: 21
      - uses: gradle/actions/setup-gradle@v4
      - run: gradle build
`},
	{"Java", []string{"mvnw"}, `      - uses: actions/setup-java@v4
        with:
          distribution: temurin
          java-version: 21
      - run: ./mvnw -B verify
`},
	{"Java", []string{"pom.xml"}, `      - uses: actions/setup-java@v4
        with:
          distribution: temurin
          java-version: 21
      - run: apt-get update && apt-get install -y maven
      - run: mvn -B verify
`},
}

// SuggestStarterWorkflow picks a starter workflow from the files at the root of the commit, it returns nil when none fits
func SuggestStarterWorkflow(ctx context.Context, gitRepo *git.Repository, commit *git.Commit) *StarterWorkflow {
	for _, starter := range starterWorkflowSteps {
		for _, file := range starter.files {
			if _, err := commit.GetTreeEntryByPath(ctx, gitRepo, file); err == nil {
				return &StarterWorkflow{
					Language: starter.language,
					Path:     setting.Actions.WorkflowDirs[0] + "/ci.yml",
					Content:  starterWorkflowHead + starter.steps,
				}
			}
		}
	}
	return nil
}
