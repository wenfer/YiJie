package config

import (
	"fmt"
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

// activeWorkflow handles the repository's line-oriented workflow syntax.
// Comments neither satisfy a required gate nor count as disabled steps.
func activeWorkflow(raw string) (string, error) {
	var active strings.Builder
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			line = line[:i]
		}
		line = strings.TrimRight(line, " \t\r")
		if line == "" {
			continue
		}
		field := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		key, value, _ := strings.Cut(field, ":")
		key = strings.ToLower(strings.Trim(strings.TrimSpace(key), "\"'"))
		value = strings.ToLower(strings.TrimSpace(value))
		value = strings.Trim(value, "\"'")
		if strings.HasPrefix(value, "${{") && strings.HasSuffix(value, "}}") {
			value = strings.TrimSpace(value[3 : len(value)-2])
		}
		if (key == "if" && value == "false") || (key == "continue-on-error" && value == "true") {
			return "", fmt.Errorf("workflow disables a required gate: %s", field)
		}
		active.WriteString(line)
		active.WriteByte('\n')
	}
	return active.String(), nil
}

// Only inspect run commands, including indented block scalars. Step names
// and descriptive text must not stand in for an executable gate.
func ciCommands(workflow string) []string {
	var commands []string
	blockIndent := -1
	for _, line := range strings.Split(workflow, "\n") {
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(trimmed)
		if blockIndent >= 0 && indent > blockIndent {
			commands = append(commands, trimmed)
			continue
		}
		blockIndent = -1
		command, ok := strings.CutPrefix(strings.TrimPrefix(trimmed, "- "), "run:")
		if !ok {
			continue
		}
		command = strings.TrimSpace(command)
		if strings.HasPrefix(command, "|") || strings.HasPrefix(command, ">") {
			blockIndent = indent
		} else {
			commands = append(commands, strings.Trim(command, "\"'"))
		}
	}
	return commands
}

// R-O4: 禁止通过注释/删除步骤关闭 CI 测试门禁；慢压测只能用 -skip 白名单。
func TestCIGatesPresentAndNotCommentedOut(t *testing.T) {
	ci, err := activeWorkflow(repoFile(t, ".github/workflows/ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	commands := ciCommands(ci)
	require := func(prefix, argument string) {
		t.Helper()
		for _, command := range commands {
			command = strings.TrimPrefix(command, "CGO_ENABLED=0 ")
			if strings.HasPrefix(command+" ", prefix+" ") && (argument == "" || strings.Contains(" "+command+" ", " "+argument+" ")) {
				return
			}
		}
		t.Errorf("ci.yml missing active gate %q with %q", prefix, argument)
	}
	require("go vet ./...", "")
	for _, pkg := range []string{"kernel", "organize", "library", "transcode", "sandbox"} {
		require("go test -race", "./internal/"+pkg)
	}
	require("go test -count=1", "-skip TestScale100kItemsAnd1000ProgressUpdates ./...")
	require("go run", "./cmd/yijie contract-test")
	for _, arch := range []string{"amd64", "arm64"} {
		prefix := "GOOS=linux GOARCH=" + arch + " go build"
		require(prefix, "./cmd/yijie")
		require(prefix, "./cmd/example-v2-plugin")
	}
}

// R-O4: 镜像发布必须由 quality-gate 复用 ci.yml 且仅 vYY.WW.N 标签触发。
func TestReleaseWorkflowReusesCIGateAndTagOnly(t *testing.T) {
	wf, err := activeWorkflow(repoFile(t, ".github/workflows/docker-ghcr.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(wf, "uses: ./.github/workflows/ci.yml") {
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

func TestWorkflowGateDetection(t *testing.T) {
	for _, disabled := range []string{
		"if: false",
		"- if: FALSE # disabled",
		"if: ${{ false }}",
		"continue-on-error: true",
		"continue-on-error: '${{ true }}'",
	} {
		if _, err := activeWorkflow("  " + disabled); err == nil {
			t.Errorf("accepted %q", disabled)
		}
	}

	active, err := activeWorkflow(`
    # if: false
    # continue-on-error: true
    # go test is required
    - name: go vet ./...
      # run: go vet ./...
      run: go test -race ./internal/kernel # contract-test
    - run: |
        # go build
        go test ./...
`)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ciCommands(active), "\n"); got != "go test -race ./internal/kernel\ngo test ./..." {
		t.Errorf("unexpected active commands: %q", got)
	}
}
