package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoFile reads a repository-root-relative file from a package test working directory.
func repoFile(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(raw)
}

// ADR-011 / R-O4: Jellyfin 对外基线版本变更必须同步落在 docs/adr/ 的基线 ADR 中，
// 否则测试失败（禁止只改 config.JellyfinVer 而无 ADR 记录）。
func TestJellyfinBaselineBackedByADR(t *testing.T) {
	adrDir := filepath.Join("..", "..", "docs", "adr")
	matches, err := filepath.Glob(filepath.Join(adrDir, "*jellyfin*baseline*.md"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("missing Jellyfin baseline ADR in docs/adr (glob err=%v)", err)
	}
	found := false
	for _, m := range matches {
		raw, rErr := os.ReadFile(m)
		if rErr == nil && strings.Contains(string(raw), JellyfinVer) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("docs/adr Jellyfin baseline ADR must reference current JellyfinVer %q; update the ADR when changing the baseline", JellyfinVer)
	}
}

// R-O4: 禁止通过注释/删除步骤关闭 CI 测试门禁；慢压测只能用 -skip 白名单。
func TestCIGatesPresentAndNotCommentedOut(t *testing.T) {
	ci := repoFile(t, ".github/workflows/ci.yml")
	required := []string{
		"go vet ./...",
		"go test -race",
		"go test -count=1",
		"contract-test",
		"GOOS=linux GOARCH=amd64",
		"GOOS=linux GOARCH=arm64",
		"-skip TestScale100kItemsAnd1000ProgressUpdates",
	}
	for _, token := range required {
		if !strings.Contains(ci, token) {
			t.Fatalf("ci.yml missing required gate %q (gates must not be disabled; slow tests use -skip allowlist)", token)
		}
	}
	for _, line := range strings.Split(ci, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "#") {
			continue
		}
		lower := strings.ToLower(trimmed)
		for _, banned := range []string{"go test", "go vet", "contract-test", "go build"} {
			if strings.Contains(lower, banned) {
				t.Fatalf("ci.yml appears to comment out a test gate: %q", trimmed)
			}
		}
	}
}

// R-O4: 镜像发布必须由 quality-gate 复用 ci.yml 且仅 vYY.WW.N 标签触发。
func TestReleaseWorkflowReusesCIGateAndTagOnly(t *testing.T) {
	wf := repoFile(t, ".github/workflows/docker-ghcr.yml")
	if !strings.Contains(wf, "./.github/workflows/ci.yml") {
		t.Fatalf("docker-ghcr.yml must call ci.yml as quality-gate")
	}
	if !strings.Contains(wf, "needs: quality-gate") {
		t.Fatalf("docker-ghcr.yml version/build jobs must depend on quality-gate")
	}
	// 触发段只允许 push.tags，不允许 branches 或 workflow_dispatch 绕过门禁。
	onSection := wf
	if idx := strings.Index(wf, "jobs:"); idx >= 0 {
		onSection = wf[:idx]
	}
	if strings.Contains(onSection, "branches:") || strings.Contains(onSection, "workflow_dispatch") {
		t.Fatalf("docker-ghcr.yml trigger section must be tag-only and must not expose workflow_dispatch")
	}
	if !strings.Contains(onSection, "tags:") {
		t.Fatalf("docker-ghcr.yml must trigger on version tags")
	}
}
