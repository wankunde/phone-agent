package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"phone-agent/internal/domain"
	"phone-agent/internal/provider"
	"phone-agent/internal/store"
)

func testManager(t *testing.T) (*Manager, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return NewManager(st, provider.NewRegistry(provider.MockAdapter{})), st
}

func TestCommandIsPersistedAndDispatchedOnce(t *testing.T) {
	manager, st := testManager(t)
	ctx := context.Background()
	workspace, err := manager.AddWorkspace(ctx, "repo", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.CreateSession(ctx, domain.CreateSessionRequest{
		Provider: domain.ProviderMock, WorkspaceID: workspace.ID, Title: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(ctx)
	if _, err := manager.AcquireControl(ctx, session.ID, "phone", false); err != nil {
		t.Fatal(err)
	}
	request := SendRequest{
		SessionID: session.ID, DeviceID: "phone", CommandID: "same-command",
		Kind: "turn", Payload: json.RawMessage(`{"text":"hello"}`),
	}
	if _, err := manager.Send(ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Send(ctx, request); err != nil {
		t.Fatal(err)
	}
	events, err := st.EventsAfter(ctx, session.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	userMessages := 0
	for _, event := range events {
		if event.Type == "message.user" {
			userMessages++
		}
	}
	if userMessages != 1 {
		t.Fatalf("message.user events = %d, want one", userMessages)
	}
}

func TestOnlyOneDeviceControlAndDecisionWinsOnce(t *testing.T) {
	manager, st := testManager(t)
	ctx := context.Background()
	workspace, err := manager.AddWorkspace(ctx, "repo", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.CreateSession(ctx, domain.CreateSessionRequest{Provider: domain.ProviderMock, WorkspaceID: workspace.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(ctx)
	if _, err := manager.AcquireControl(ctx, session.ID, "phone-a", false); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.AcquireControl(ctx, session.ID, "phone-b", false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("second controller = %v, want conflict", err)
	}
	command, err := manager.Send(ctx, SendRequest{
		SessionID: session.ID, DeviceID: "phone-a", CommandID: "ask", Kind: "turn",
		Payload: json.RawMessage(`{"text":"please approve this"}`),
	})
	if err != nil || command.Status != "dispatched" {
		t.Fatalf("send: %#v %v", command, err)
	}
	var approval domain.Approval
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		approvals, _ := st.Approvals(ctx, session.ID)
		if len(approvals) == 1 {
			approval = approvals[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if approval.ID == "" {
		t.Fatal("approval was not persisted")
	}
	if err := manager.DecideApproval(ctx, approval.ID, "phone-a", false, true); err != nil {
		t.Fatal(err)
	}
	if err := manager.DecideApproval(ctx, approval.ID, "phone-a", false, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("second decision = %v, want conflict", err)
	}
}

func TestChangesComeFromGitNotProviderClaims(t *testing.T) {
	manager, _ := testManager(t)
	ctx := context.Background()
	repository := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", repository}, args...)...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	git("init", "-q")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repository, "hello.txt"), []byte("before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "hello.txt")
	git("commit", "-qm", "initial")
	if err := os.WriteFile(filepath.Join(repository, "hello.txt"), []byte("after\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace, err := manager.AddWorkspace(ctx, "repo", repository)
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.CreateSession(ctx, domain.CreateSessionRequest{
		Provider: domain.ProviderMock, WorkspaceID: workspace.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	changes, err := manager.Changes(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !changes.Available || len(changes.Files) != 1 || changes.Files[0].Path != "hello.txt" {
		t.Fatalf("changes = %#v", changes)
	}
	if !strings.Contains(changes.Diff, "-before") || !strings.Contains(changes.Diff, "+after") {
		t.Fatalf("diff = %q", changes.Diff)
	}
}

func TestInterruptInvalidatesPendingApproval(t *testing.T) {
	manager, st := testManager(t)
	ctx := context.Background()
	workspace, err := manager.AddWorkspace(ctx, "repo", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.CreateSession(ctx, domain.CreateSessionRequest{Provider: domain.ProviderMock, WorkspaceID: workspace.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(ctx)
	if _, err := manager.AcquireControl(ctx, session.ID, "phone", false); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Send(ctx, SendRequest{
		SessionID: session.ID, DeviceID: "phone", CommandID: "start", Kind: "turn",
		Payload: json.RawMessage(`{"text":"please approve this"}`),
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		approvals, _ := st.Approvals(ctx, session.ID)
		if len(approvals) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := manager.Send(ctx, SendRequest{
		SessionID: session.ID, DeviceID: "phone", CommandID: "stop", Kind: "interrupt",
		Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	approvals, err := st.Approvals(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(approvals) != 1 || approvals[0].Status != domain.ApprovalCanceled {
		t.Fatalf("approvals after interrupt = %#v", approvals)
	}
}
