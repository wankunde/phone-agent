package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"phone-agent/internal/domain"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func addSession(t *testing.T, st *Store) domain.Session {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	workspace := domain.Workspace{ID: "workspace", Name: "test", Path: t.TempDir(), CreatedAt: now}
	if err := st.AddWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	session := domain.Session{
		ID: "session", Provider: domain.ProviderMock, Mode: domain.ModeStructured,
		WorkspaceID: workspace.ID, Title: "test", Status: domain.StatusReady, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestPairingIsSingleUseAndExpires(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()
	if err := st.AddPairing(ctx, "good", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := st.ConsumePairing(ctx, "good", now); err != nil {
		t.Fatalf("first use: %v", err)
	}
	if err := st.ConsumePairing(ctx, "good", now); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("second use = %v, want unauthorized", err)
	}
	if err := st.AddPairing(ctx, "old", now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := st.ConsumePairing(ctx, "old", now); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired code = %v, want unauthorized", err)
	}
}

func TestApprovalCanOnlyBeDecidedOnce(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	addSession(t, st)
	approval := domain.Approval{
		ID: "approval", SessionID: "session", ProviderRequestID: "provider-id",
		Title: "Run", Detail: json.RawMessage(`{"command":"echo hi"}`), Status: domain.ApprovalPending, CreatedAt: time.Now(),
	}
	if err := st.CreateApproval(ctx, approval); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DecideApproval(ctx, approval.ID, "approved", "phone", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DecideApproval(ctx, approval.ID, "denied", "other-phone", time.Now()); !errors.Is(err, ErrConflict) {
		t.Fatalf("second decision = %v, want conflict", err)
	}
	got, err := st.Approval(ctx, approval.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.ApprovalApproved || got.DecidedBy != "phone" {
		t.Fatalf("approval = %#v", got)
	}
}

func TestEventSequenceAndCommandIdempotency(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	addSession(t, st)
	one, err := st.AppendEvent(ctx, "session", "one", map[string]any{"value": 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	two, err := st.AppendEvent(ctx, "session", "two", map[string]any{"value": 2}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if one.Sequence != 1 || two.Sequence != 2 {
		t.Fatalf("sequences = %d, %d", one.Sequence, two.Sequence)
	}
	events, err := st.EventsAfter(ctx, "session", 1, 10)
	if err != nil || len(events) != 1 || events[0].Sequence != 2 {
		t.Fatalf("events = %#v, %v", events, err)
	}
	command := domain.Command{
		ID: "command", SessionID: "session", Kind: "turn", Payload: json.RawMessage(`{"text":"hello"}`),
		Status: "received", CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if _, fresh, err := st.ReserveCommand(ctx, command); err != nil || !fresh {
		t.Fatalf("first reserve: fresh=%v err=%v", fresh, err)
	}
	if _, fresh, err := st.ReserveCommand(ctx, command); err != nil || fresh {
		t.Fatalf("second reserve: fresh=%v err=%v", fresh, err)
	}
}
