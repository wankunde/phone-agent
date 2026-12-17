package app

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type FileChange struct {
	Path      string `json:"path"`
	Status    string `json:"status"`
	Untracked bool   `json:"untracked,omitempty"`
}

type WorkspaceChanges struct {
	Available bool         `json:"available"`
	Reason    string       `json:"reason,omitempty"`
	Files     []FileChange `json:"files"`
	Diff      string       `json:"diff"`
	Truncated bool         `json:"truncated"`
}

type cappedBuffer struct {
	buffer    bytes.Buffer
	remaining int
	total     int
}

func (b *cappedBuffer) Write(data []byte) (int, error) {
	original := len(data)
	b.total += original
	if b.remaining > 0 {
		part := data
		if len(part) > b.remaining {
			part = part[:b.remaining]
		}
		_, _ = b.buffer.Write(part)
		b.remaining -= len(part)
	}
	// Reporting the full length keeps git running while excess bytes are discarded.
	return original, nil
}

func gitOutput(ctx context.Context, directory string, args ...string) (string, bool, error) {
	commandContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	command := exec.CommandContext(commandContext, "git", append([]string{"-C", directory}, args...)...)
	output := &cappedBuffer{remaining: 1024 * 1024}
	command.Stdout = output
	var stderr bytes.Buffer
	command.Stderr = &stderr
	err := command.Run()
	if err != nil {
		return output.buffer.String(), output.total > 1024*1024, fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()))
	}
	return output.buffer.String(), output.total > 1024*1024, nil
}

func (m *Manager) Changes(ctx context.Context, sessionID string) (WorkspaceChanges, error) {
	session, err := m.store.Session(ctx, sessionID)
	if err != nil {
		return WorkspaceChanges{}, err
	}
	workspace, err := m.store.Workspace(ctx, session.WorkspaceID)
	if err != nil {
		return WorkspaceChanges{}, err
	}
	if !workspace.IsGit {
		return WorkspaceChanges{
			Available: false, Reason: "This workspace is not a Git repository, so authoritative diffs are unavailable.",
		}, nil
	}
	status, _, err := gitOutput(ctx, workspace.Path, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return WorkspaceChanges{}, err
	}
	files := parseGitStatus(status)
	unstaged, truncatedOne, _ := gitOutput(ctx, workspace.Path, "diff", "--no-ext-diff", "--no-color", "--")
	staged, truncatedTwo, _ := gitOutput(ctx, workspace.Path, "diff", "--cached", "--no-ext-diff", "--no-color", "--")
	diff := strings.TrimSpace(staged + unstaged)
	return WorkspaceChanges{
		Available: true, Files: files, Diff: diff, Truncated: truncatedOne || truncatedTwo,
	}, nil
}

func parseGitStatus(raw string) []FileChange {
	records := strings.Split(raw, "\x00")
	var files []FileChange
	for index := 0; index < len(records); index++ {
		record := records[index]
		if len(record) < 4 {
			continue
		}
		code, name := record[:2], record[3:]
		change := FileChange{Path: name, Status: statusName(code), Untracked: code == "??"}
		files = append(files, change)
		if strings.ContainsAny(code, "RC") {
			index++
		}
	}
	return files
}

func statusName(code string) string {
	switch {
	case code == "??":
		return "untracked"
	case strings.Contains(code, "A"):
		return "added"
	case strings.Contains(code, "D"):
		return "deleted"
	case strings.Contains(code, "R"):
		return "renamed"
	case strings.Contains(code, "C"):
		return "copied"
	case strings.Contains(code, "M"):
		return "modified"
	default:
		return "changed"
	}
}
