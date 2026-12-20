package toolwatch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
)

type mockNotificationService struct {
	syntrav1connect.UnimplementedNotificationServiceHandler
	mu    sync.Mutex
	items map[string][]*v1.NotificationItem
	push  chan uint64
	watch func(ctx context.Context, req *connect.Request[v1.WatchNotificationsRequest], stream *connect.ServerStream[v1.WatchNotificationsResponse]) error
}

func (m *mockNotificationService) GetNotificationSummary(_ context.Context, req *connect.Request[v1.GetNotificationSummaryRequest]) (*connect.Response[v1.GetNotificationSummaryResponse], error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var last uint64
	for _, it := range m.items[req.Msg.WorkspaceId] {
		if it.Sequence > last {
			last = it.Sequence
		}
	}
	return connect.NewResponse(&v1.GetNotificationSummaryResponse{LastSequence: last}), nil
}

func (m *mockNotificationService) ListNotifications(_ context.Context, req *connect.Request[v1.ListNotificationsRequest]) (*connect.Response[v1.ListNotificationsResponse], error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*v1.NotificationItem
	next := req.Msg.AfterSequence
	for _, it := range m.items[req.Msg.WorkspaceId] {
		if it.Sequence > req.Msg.AfterSequence {
			out = append(out, it)
			if it.Sequence > next {
				next = it.Sequence
			}
		}
	}
	return connect.NewResponse(&v1.ListNotificationsResponse{
		Items:             out,
		NextAfterSequence: next,
	}), nil
}

func (m *mockNotificationService) WatchNotifications(ctx context.Context, req *connect.Request[v1.WatchNotificationsRequest], stream *connect.ServerStream[v1.WatchNotificationsResponse]) error {
	if m.watch != nil {
		return m.watch(ctx, req, stream)
	}
	if err := stream.Send(&v1.WatchNotificationsResponse{LastSequence: 1}); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case seq := <-m.push:
			if err := stream.Send(&v1.WatchNotificationsResponse{LastSequence: seq}); err != nil {
				return err
			}
		}
	}
}

type mockNotifier struct {
	mu     sync.Mutex
	events [][2]string
	done   chan struct{}
}

func (n *mockNotifier) Notify(_ context.Context, title, body string) error {
	n.mu.Lock()
	n.events = append(n.events, [2]string{title, body})
	n.mu.Unlock()
	select {
	case n.done <- struct{}{}:
	default:
	}
	return nil
}

func newMockClient(t *testing.T, svc *mockNotificationService) syntrav1connect.NotificationServiceClient {
	t.Helper()
	mux := http.NewServeMux()
	path, handler := syntrav1connect.NewNotificationServiceHandler(svc)
	mux.Handle(path, handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return syntrav1connect.NewNotificationServiceClient(srv.Client(), srv.URL)
}

func TestDaemonStreamDetectsWatchedReplyAndDirectMention(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Seed watched thread and explicit baseline cursor = 1.
	if err := store.RecordSent(ctx, RecordSentInput{
		WorkspaceID: "ws-1",
		ThreadID:    "th-watched",
		ThreadTitle: "Deploy plan",
		MessageID:   "msg-0",
		Harness:     "codex",
		SessionID:   "cx-1",
		Cwd:         "/repo/app",
	}); err != nil {
		t.Fatalf("RecordSent: %v", err)
	}
	if err := store.MarkSeeded(ctx, "ws-1", 1); err != nil {
		t.Fatalf("MarkSeeded: %v", err)
	}

	mockSvc := &mockNotificationService{
		items: make(map[string][]*v1.NotificationItem),
		push:  make(chan uint64, 4),
	}
	client := newMockClient(t, mockSvc)
	notifier := &mockNotifier{done: make(chan struct{}, 4)}

	daemon, err := NewDaemon(DaemonConfig{
		OwnerUserID:   "user-me",
		Workspaces:    []string{"ws-1"},
		Store:         store,
		Notifications: client,
		StreamClient:  client,
		Notifier:      notifier,
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}

	runDone := make(chan error, 1)
	go func() { runDone <- daemon.Run(ctx) }()

	// Push 4 events: self reply (ignored), watched reply (notified), unwatched direct mention (notified), unwatched non-mention (ignored).
	mockSvc.mu.Lock()
	mockSvc.items["ws-1"] = []*v1.NotificationItem{
		{Sequence: 2, Kind: v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED, ActorUserId: "user-me", ThreadId: "th-watched", MessageId: "msg-self"},
		{Sequence: 3, Kind: v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED, ActorUserId: "user-bob", ThreadId: "th-watched", MessageId: "msg-reply"},
		{Sequence: 4, Kind: v1.NotificationKind_NOTIFICATION_KIND_MENTIONED, ActorUserId: "user-ana", ThreadId: "th-other", MessageId: "msg-mention"},
		{Sequence: 5, Kind: v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED, ActorUserId: "user-ana", ThreadId: "th-unwatched", MessageId: "msg-noise"},
	}
	mockSvc.mu.Unlock()
	mockSvc.push <- 5

	for i := 0; i < 2; i++ {
		select {
		case <-notifier.done:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for notification %d", i+1)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cur, _, _ := store.Cursor(context.Background(), "ws-1"); cur == 5 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("daemon Run returned err: %v", err)
	}

	inbox, err := store.ListInbox(context.Background(), false)
	if err != nil {
		t.Fatalf("ListInbox: %v", err)
	}
	if len(inbox) != 2 {
		t.Fatalf("inbox len = %d, want 2: %+v", len(inbox), inbox)
	}
	cur, seeded, _ := store.Cursor(context.Background(), "ws-1")
	if !seeded || cur != 5 {
		t.Fatalf("cursor = (%d, %v), want (5, true)", cur, seeded)
	}
}

func TestDaemonReconnectsAfterCleanServerEOF(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := store.RecordSent(ctx, RecordSentInput{
		WorkspaceID: "ws-1",
		ThreadID:    "th-1",
		ThreadTitle: "EOF Test",
		MessageID:   "msg-0",
	}); err != nil {
		t.Fatalf("RecordSent: %v", err)
	}
	if err := store.MarkSeeded(ctx, "ws-1", 0); err != nil {
		t.Fatalf("MarkSeeded: %v", err)
	}

	var conns atomic.Int32
	mockSvc := &mockNotificationService{items: make(map[string][]*v1.NotificationItem)}
	mockSvc.watch = func(ctx context.Context, _ *connect.Request[v1.WatchNotificationsRequest], stream *connect.ServerStream[v1.WatchNotificationsResponse]) error {
		n := conns.Add(1)
		if n == 1 {
			// Simulate server cleanly closing stream after max lifetime (EOF, nil error).
			_ = stream.Send(&v1.WatchNotificationsResponse{LastSequence: 0})
			return nil
		}
		mockSvc.mu.Lock()
		mockSvc.items["ws-1"] = []*v1.NotificationItem{
			{Sequence: 1, Kind: v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED, ActorUserId: "user-bob", ThreadId: "th-1", MessageId: "msg-1"},
		}
		mockSvc.mu.Unlock()
		_ = stream.Send(&v1.WatchNotificationsResponse{LastSequence: 1})
		<-ctx.Done()
		return nil
	}

	client := newMockClient(t, mockSvc)
	notifier := &mockNotifier{done: make(chan struct{}, 2)}
	daemon, err := NewDaemon(DaemonConfig{
		OwnerUserID:    "user-me",
		Workspaces:     []string{"ws-1"},
		Store:          store,
		Notifications:  client,
		StreamClient:   client,
		Notifier:       notifier,
		InitialBackoff: 10 * time.Millisecond,
		ReconnectDelay: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}

	runDone := make(chan error, 1)
	go func() { runDone <- daemon.Run(ctx) }()

	select {
	case <-notifier.done:
	case <-ctx.Done():
		t.Fatalf("daemon did not reconnect after clean server EOF (conns=%d)", conns.Load())
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("daemon Run returned err: %v", err)
	}
	if conns.Load() < 2 {
		t.Fatalf("expected >= 2 stream connections, got %d", conns.Load())
	}
}

func TestDaemonDoesNotDropFirstNotificationInEmptyWorkspace(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := store.RecordSent(ctx, RecordSentInput{
		WorkspaceID: "ws-empty",
		ThreadID:    "th-first",
		ThreadTitle: "First reply",
		MessageID:   "msg-0",
	}); err != nil {
		t.Fatalf("RecordSent: %v", err)
	}

	mockSvc := &mockNotificationService{
		items: make(map[string][]*v1.NotificationItem),
		push:  make(chan uint64, 2),
	}
	client := newMockClient(t, mockSvc)
	notifier := &mockNotifier{done: make(chan struct{}, 2)}

	daemon, err := NewDaemon(DaemonConfig{
		OwnerUserID:   "user-me",
		Workspaces:    []string{"ws-empty"},
		Store:         store,
		Notifications: client,
		StreamClient:  client,
		Notifier:      notifier,
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}

	// First resync seeds empty workspace (last_sequence=0, seeded=true).
	if err := daemon.resyncWorkspace(ctx, "ws-empty"); err != nil {
		t.Fatalf("initial resync: %v", err)
	}
	cur, seeded, err := store.Cursor(ctx, "ws-empty")
	if err != nil || !seeded || cur != 0 {
		t.Fatalf("after initial resync cursor=(%d, %v, %v), want (0, true, nil)", cur, seeded, err)
	}

	// First notification arrives at sequence 1 and must NOT be dropped.
	mockSvc.items["ws-empty"] = []*v1.NotificationItem{
		{Sequence: 1, Kind: v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED, ActorUserId: "user-bob", ThreadId: "th-first", MessageId: "msg-1"},
	}
	if err := daemon.resyncWorkspace(ctx, "ws-empty"); err != nil {
		t.Fatalf("second resync: %v", err)
	}
	select {
	case <-notifier.done:
	case <-time.After(time.Second):
		t.Fatal("first notification in empty workspace was dropped")
	}
	inbox, _ := store.ListInbox(context.Background(), false)
	if len(inbox) != 1 || inbox[0].Reply.MessageID != "msg-1" {
		t.Fatalf("unexpected inbox: %+v", inbox)
	}
	cancel()
}

func TestDaemonExitsAuthRevokedOnUnauthenticated(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	mockSvc := &mockNotificationService{items: make(map[string][]*v1.NotificationItem)}
	mockSvc.watch = func(context.Context, *connect.Request[v1.WatchNotificationsRequest], *connect.ServerStream[v1.WatchNotificationsResponse]) error {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("revoked"))
	}
	if err := store.MarkSeeded(context.Background(), "ws-1", 0); err != nil {
		t.Fatal(err)
	}
	client := newMockClient(t, mockSvc)
	daemon, err := NewDaemon(DaemonConfig{
		Workspaces:    []string{"ws-1"},
		Store:         store,
		Notifications: client,
		StreamClient:  client,
		DisableNotify: true,
	})
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err = daemon.Run(ctx)
	if !errors.Is(err, ErrAuthRevoked) {
		t.Fatalf("expected ErrAuthRevoked, got %v", err)
	}
}

func TestDaemonIsolatesSingleWorkspacePermissionDenied(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, ws := range []string{"ws-denied", "ws-ok"} {
		if err := store.MarkSeeded(ctx, ws, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordSent(ctx, RecordSentInput{WorkspaceID: "ws-ok", ThreadID: "th-ok", ThreadTitle: "OK", MessageID: "m0"}); err != nil {
		t.Fatal(err)
	}

	mockSvc := &mockNotificationService{items: make(map[string][]*v1.NotificationItem)}
	mockSvc.watch = func(ctx context.Context, req *connect.Request[v1.WatchNotificationsRequest], stream *connect.ServerStream[v1.WatchNotificationsResponse]) error {
		if req.Msg.WorkspaceId == "ws-denied" {
			return connect.NewError(connect.CodePermissionDenied, errors.New("removed"))
		}
		mockSvc.mu.Lock()
		mockSvc.items["ws-ok"] = []*v1.NotificationItem{
			{Sequence: 1, Kind: v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED, ActorUserId: "user-bob", ThreadId: "th-ok", MessageId: "m1"},
		}
		mockSvc.mu.Unlock()
		_ = stream.Send(&v1.WatchNotificationsResponse{LastSequence: 1})
		<-ctx.Done()
		return nil
	}
	client := newMockClient(t, mockSvc)
	notifier := &mockNotifier{done: make(chan struct{}, 2)}
	daemon, err := NewDaemon(DaemonConfig{
		OwnerUserID:   "user-me",
		Workspaces:    []string{"ws-denied", "ws-ok"},
		Store:         store,
		Notifications: client,
		StreamClient:  client,
		Notifier:      notifier,
	})
	if err != nil {
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() { runDone <- daemon.Run(ctx) }()

	select {
	case <-notifier.done:
	case <-ctx.Done():
		t.Fatal("ws-ok notification was blocked by ws-denied")
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDaemonRefreshesNewWorkspaces(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, ws := range []string{"ws-1", "ws-2"} {
		if err := store.MarkSeeded(ctx, ws, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordSent(ctx, RecordSentInput{WorkspaceID: "ws-2", ThreadID: "th-2", ThreadTitle: "New WS", MessageID: "m0"}); err != nil {
		t.Fatal(err)
	}

	var refreshed atomic.Bool
	mockSvc := &mockNotificationService{items: make(map[string][]*v1.NotificationItem)}
	mockSvc.watch = func(ctx context.Context, req *connect.Request[v1.WatchNotificationsRequest], stream *connect.ServerStream[v1.WatchNotificationsResponse]) error {
		if req.Msg.WorkspaceId == "ws-2" {
			mockSvc.mu.Lock()
			mockSvc.items["ws-2"] = []*v1.NotificationItem{
				{Sequence: 1, Kind: v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED, ActorUserId: "user-bob", ThreadId: "th-2", MessageId: "m1"},
			}
			mockSvc.mu.Unlock()
			_ = stream.Send(&v1.WatchNotificationsResponse{LastSequence: 1})
		}
		<-ctx.Done()
		return nil
	}
	client := newMockClient(t, mockSvc)
	notifier := &mockNotifier{done: make(chan struct{}, 2)}
	daemon, err := NewDaemon(DaemonConfig{
		OwnerUserID:     "user-me",
		Workspaces:      []string{"ws-1"},
		RefreshInterval: 20 * time.Millisecond,
		RefreshWorkspaces: func(context.Context) ([]string, error) {
			refreshed.Store(true)
			return []string{"ws-1", "ws-2"}, nil
		},
		Store:         store,
		Notifications: client,
		StreamClient:  client,
		Notifier:      notifier,
	})
	if err != nil {
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() { runDone <- daemon.Run(ctx) }()

	select {
	case <-notifier.done:
	case <-ctx.Done():
		t.Fatalf("did not start watching refreshed workspace ws-2 (refreshed=%v)", refreshed.Load())
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDaemonEnforcesOSNotifyCooldownDuringBurst(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := store.RecordSent(ctx, RecordSentInput{
		WorkspaceID: "ws-burst",
		ThreadID:    "th-burst",
		ThreadTitle: "Burst thread",
		MessageID:   "msg-0",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeeded(ctx, "ws-burst", 0); err != nil {
		t.Fatal(err)
	}

	mockSvc := &mockNotificationService{items: map[string][]*v1.NotificationItem{
		"ws-burst": {
			{Sequence: 1, Kind: v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED, ActorUserId: "user-bob", ThreadId: "th-burst", MessageId: "msg-1"},
			{Sequence: 2, Kind: v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED, ActorUserId: "user-bob", ThreadId: "th-burst", MessageId: "msg-2"},
			{Sequence: 3, Kind: v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED, ActorUserId: "user-bob", ThreadId: "th-burst", MessageId: "msg-3"},
		},
	}}
	client := newMockClient(t, mockSvc)
	notifier := &mockNotifier{done: make(chan struct{}, 4)}

	baseTime := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	daemon, err := NewDaemon(DaemonConfig{
		OwnerUserID:   "user-me",
		Workspaces:    []string{"ws-burst"},
		Store:         store,
		Notifications: client,
		StreamClient:  client,
		Notifier:      notifier,
		Now:           func() time.Time { return baseTime },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := daemon.resyncWorkspace(ctx, "ws-burst"); err != nil {
		t.Fatalf("resyncWorkspace: %v", err)
	}
	daemon.notifyWG.Wait()

	inbox, err := store.ListInbox(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox) != 3 {
		t.Fatalf("expected all 3 replies recorded in inbox, got %d", len(inbox))
	}
	notifier.mu.Lock()
	eventCount := len(notifier.events)
	notifier.mu.Unlock()
	if eventCount != 1 {
		t.Fatalf("expected cooldown to collapse burst to 1 OS notification, got %d", eventCount)
	}
}
