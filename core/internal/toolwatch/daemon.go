package toolwatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"connectrpc.com/connect"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
)

const (
	osNotifyCooldown       = 30 * time.Second
	defaultInitialBackoff  = time.Second
	defaultMaxBackoff      = 30 * time.Second
	defaultReconnectDelay  = 250 * time.Millisecond
	defaultRefreshInterval = 60 * time.Second
	defaultStatusHeartbeat = 30 * time.Second
	healthyStreamThreshold = 5 * time.Second
	errorResetThreshold    = 30 * time.Second
	notifyQueueLimit       = 4
	notifyAcquireTimeout   = 100 * time.Millisecond

	// ExitAuthRevoked tells systemd (RestartPreventExitStatus=78) not to restart-loop
	// after tool credentials are permanently revoked or expired.
	ExitAuthRevoked = 78
)

var (
	// ErrAuthRevoked indicates tool credentials are permanently unauthenticated or
	// all watched workspaces denied access.
	ErrAuthRevoked     = errors.New("watch credentials revoked or expired")
	errWorkspaceDenied = errors.New("workspace denied access")
)

// DaemonConfig configures a real-time WatchNotifications daemon.
type DaemonConfig struct {
	ProfileDir    string
	OwnerUserID   string
	Token         string
	Workspaces    []string
	WatchedOnly   bool
	Once          bool
	DisableNotify bool

	RefreshWorkspaces func(context.Context) ([]string, error)
	RefreshInterval   time.Duration
	StatusHeartbeat   time.Duration
	ReconnectDelay    time.Duration
	InitialBackoff    time.Duration

	Store         *Store
	Notifications syntrav1connect.NotificationServiceClient
	StreamClient  syntrav1connect.NotificationServiceClient
	Threads       syntrav1connect.ThreadServiceClient
	WorkspacesAPI syntrav1connect.WorkspaceServiceClient
	Notifier      Notifier
	Log           io.Writer
	Now           func() time.Time
}

// Daemon supervises WatchNotifications streams across workspaces and records
// detected replies into the local SQLite store.
type Daemon struct {
	cfg          DaemonConfig
	mu           sync.Mutex
	members      map[string]map[string]string // workspaceID -> userID -> displayName
	titles       map[string]string            // workspaceID/threadID -> title
	lastOSNotify map[string]time.Time         // workspaceID/threadID -> latest reserved/sent alert time
	notifySem    chan struct{}
	notifyWG     sync.WaitGroup
}

// NewDaemon constructs a Daemon with sane defaults.
func NewDaemon(cfg DaemonConfig) (*Daemon, error) {
	if cfg.Store == nil {
		return nil, errors.New("watch store is required")
	}
	if cfg.Notifications == nil {
		return nil, errors.New("notification client is required")
	}
	if cfg.StreamClient == nil {
		cfg.StreamClient = cfg.Notifications
	}
	if cfg.Notifier == nil && !cfg.DisableNotify {
		cfg.Notifier = OSNotifier{}
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	if cfg.RefreshInterval <= 0 {
		cfg.RefreshInterval = defaultRefreshInterval
	}
	if cfg.StatusHeartbeat <= 0 {
		cfg.StatusHeartbeat = defaultStatusHeartbeat
	}
	if cfg.ReconnectDelay <= 0 {
		cfg.ReconnectDelay = defaultReconnectDelay
	}
	if cfg.InitialBackoff <= 0 {
		cfg.InitialBackoff = defaultInitialBackoff
	}
	return &Daemon{
		cfg:          cfg,
		members:      make(map[string]map[string]string),
		titles:       make(map[string]string),
		lastOSNotify: make(map[string]time.Time),
		notifySem:    make(chan struct{}, notifyQueueLimit),
	}, nil
}

// Run executes either a single resync pass (Once=true) or long-lived
// WatchNotifications streams until ctx is cancelled or credentials are revoked.
func (d *Daemon) Run(ctx context.Context) error {
	if len(d.cfg.Workspaces) == 0 && d.cfg.RefreshWorkspaces == nil {
		return errors.New("no accessible workspaces to watch")
	}
	if d.cfg.Once {
		for _, ws := range d.cfg.Workspaces {
			if err := d.resyncWorkspace(ctx, ws); err != nil {
				return err
			}
		}
		d.notifyWG.Wait()
		return nil
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	startedAt := d.cfg.Now()
	var (
		stateMu      sync.Mutex
		wg           sync.WaitGroup
		active       = make(map[string]struct{})
		denied       = make(map[string]struct{})
		shuttingDown bool
		errCh        = make(chan error, 1)
	)

	activeList := func() []string {
		stateMu.Lock()
		defer stateMu.Unlock()
		out := make([]string, 0, len(active))
		for id := range active {
			out = append(out, id)
		}
		return out
	}

	writeStatus := func(connected bool, lastErr string) {
		if d.cfg.ProfileDir == "" {
			return
		}
		pid := 0
		if connected {
			pid = os.Getpid()
		}
		_ = WriteStatus(d.cfg.ProfileDir, DaemonStatus{
			PID:         pid,
			StartedAt:   startedAt,
			Workspaces:  activeList(),
			Connected:   connected,
			LastError:   lastErr,
			WatchedOnly: d.cfg.WatchedOnly,
		})
	}

	startWorkspace := func(workspaceID string) bool {
		if workspaceID == "" {
			return false
		}
		stateMu.Lock()
		if shuttingDown {
			stateMu.Unlock()
			return false
		}
		if _, ok := active[workspaceID]; ok {
			stateMu.Unlock()
			return false
		}
		if _, ok := denied[workspaceID]; ok {
			stateMu.Unlock()
			return false
		}
		active[workspaceID] = struct{}{}
		wg.Add(1)
		stateMu.Unlock()

		go func() {
			defer wg.Done()
			err := d.watchWorkspaceLoop(ctx, workspaceID)
			stateMu.Lock()
			delete(active, workspaceID)
			if errors.Is(err, errWorkspaceDenied) {
				denied[workspaceID] = struct{}{}
				remaining := len(active)
				stateMu.Unlock()
				if remaining == 0 && ctx.Err() == nil && d.cfg.RefreshWorkspaces == nil {
					select {
					case errCh <- fmt.Errorf("%w: all workspaces denied access", ErrAuthRevoked):
					default:
					}
					cancel()
				}
				return
			}
			stateMu.Unlock()
			if err != nil && ctx.Err() == nil {
				select {
				case errCh <- err:
				default:
				}
				cancel()
			}
		}()
		return true
	}

	for _, ws := range d.cfg.Workspaces {
		startWorkspace(ws)
	}
	writeStatus(true, "")

	var refreshCh <-chan time.Time
	if d.cfg.RefreshWorkspaces != nil {
		rt := time.NewTicker(d.cfg.RefreshInterval)
		defer rt.Stop()
		refreshCh = rt.C
	}

	var statusCh <-chan time.Time
	if d.cfg.ProfileDir != "" {
		st := time.NewTicker(d.cfg.StatusHeartbeat)
		defer st.Stop()
		statusCh = st.C
	}

	var fatal error
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case fatal = <-errCh:
			break loop
		case <-refreshCh:
			rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
			list, err := d.cfg.RefreshWorkspaces(rctx)
			rcancel()
			if err != nil {
				if connect.CodeOf(err) == connect.CodeUnauthenticated {
					fatal = fmt.Errorf("%w: %v", ErrAuthRevoked, err)
					cancel()
					break loop
				}
				d.logf("workspace refresh failed: %v", err)
				continue
			}
			added := false
			for _, ws := range list {
				if startWorkspace(ws) {
					added = true
					d.logf("started watching new workspace %s", ws)
				}
			}
			if added {
				writeStatus(true, "")
			}
		case <-statusCh:
			writeStatus(true, "")
		}
	}

	stateMu.Lock()
	shuttingDown = true
	stateMu.Unlock()
	cancel()
	wg.Wait()
	d.notifyWG.Wait()
	if fatal != nil {
		writeStatus(false, fatal.Error())
	} else {
		writeStatus(false, "")
	}
	return fatal
}

func (d *Daemon) watchWorkspaceLoop(ctx context.Context, workspaceID string) error {
	backoff := d.cfg.InitialBackoff
	for {
		if ctx.Err() != nil {
			return nil
		}
		started := d.cfg.Now()
		err := d.watchWorkspaceOnce(ctx, workspaceID)
		if ctx.Err() != nil {
			return nil
		}
		elapsed := d.cfg.Now().Sub(started)
		if err == nil {
			// The server cleanly closes notification streams after its max lifetime
			// (~2 minutes). Always reconnect on clean EOF.
			wait := backoff
			if elapsed >= healthyStreamThreshold {
				backoff = d.cfg.InitialBackoff
				wait = d.cfg.ReconnectDelay
			} else {
				backoff *= 2
				if backoff > defaultMaxBackoff {
					backoff = defaultMaxBackoff
				}
			}
			d.logf("workspace %s stream ended cleanly after %s; reconnecting in %s", workspaceID, elapsed.Round(time.Millisecond), wait)
			if !sleepCtx(ctx, wait) {
				return nil
			}
			continue
		}
		if connect.CodeOf(err) == connect.CodeUnauthenticated {
			return fmt.Errorf("%w: workspace %s (%v)", ErrAuthRevoked, workspaceID, err)
		}
		if connect.CodeOf(err) == connect.CodePermissionDenied {
			d.logf("workspace %s permission denied (%v); stopping watch for this workspace", workspaceID, err)
			return errWorkspaceDenied
		}
		if elapsed >= errorResetThreshold {
			backoff = d.cfg.InitialBackoff
		}
		d.logf("workspace %s stream disconnected (%v); reconnecting in %s", workspaceID, err, backoff)
		if !sleepCtx(ctx, backoff) {
			return nil
		}
		backoff *= 2
		if backoff > defaultMaxBackoff {
			backoff = defaultMaxBackoff
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (d *Daemon) watchWorkspaceOnce(ctx context.Context, workspaceID string) error {
	// Always resync on connect/reconnect so events missed while offline are captured.
	if err := d.resyncWorkspace(ctx, workspaceID); err != nil {
		return err
	}
	req := bearerReq(d.cfg.Token, &v1.WatchNotificationsRequest{WorkspaceId: workspaceID})
	stream, err := d.cfg.StreamClient.WatchNotifications(ctx, req)
	if err != nil {
		return err
	}
	defer stream.Close()

	for stream.Receive() {
		frame := stream.Msg()
		if frame == nil || frame.Heartbeat {
			continue
		}
		cur, seeded, err := d.cfg.Store.Cursor(ctx, workspaceID)
		if err != nil {
			return err
		}
		if !seeded || frame.LastSequence > cur {
			if err := d.resyncWorkspace(ctx, workspaceID); err != nil {
				return err
			}
		}
	}
	if err := stream.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

func (d *Daemon) resyncWorkspace(ctx context.Context, workspaceID string) error {
	cursor, seeded, err := d.cfg.Store.Cursor(ctx, workspaceID)
	if err != nil {
		return err
	}
	// On very first run for this workspace, record the explicit seeded baseline so
	// historical notifications do not flood the user while sequence 1 in an empty
	// workspace is still delivered normally afterwards.
	if !seeded {
		sumRes, err := d.cfg.Notifications.GetNotificationSummary(ctx, bearerReq(d.cfg.Token, &v1.GetNotificationSummaryRequest{
			WorkspaceId: workspaceID,
		}))
		if err != nil {
			return err
		}
		return d.cfg.Store.MarkSeeded(context.WithoutCancel(ctx), workspaceID, sumRes.Msg.GetLastSequence())
	}

	for {
		res, err := d.cfg.Notifications.ListNotifications(ctx, bearerReq(d.cfg.Token, &v1.ListNotificationsRequest{
			WorkspaceId:   workspaceID,
			AfterSequence: cursor,
			PageSize:      50,
		}))
		if err != nil {
			return err
		}
		for _, item := range res.Msg.Items {
			if err := d.handleNotification(ctx, workspaceID, item); err != nil {
				return err
			}
			if item.Sequence > cursor {
				cursor = item.Sequence
			}
		}
		if res.Msg.NextAfterSequence > cursor {
			cursor = res.Msg.NextAfterSequence
		}
		if err := d.cfg.Store.SetCursor(context.WithoutCancel(ctx), workspaceID, cursor); err != nil {
			return err
		}
		if !res.Msg.HasMore || len(res.Msg.Items) == 0 {
			break
		}
	}
	return nil
}

func (d *Daemon) handleNotification(ctx context.Context, workspaceID string, item *v1.NotificationItem) error {
	if item == nil || item.ThreadId == "" || item.MessageId == "" {
		return nil
	}
	// Never notify on our own actions.
	if d.cfg.OwnerUserID != "" && item.ActorUserId == d.cfg.OwnerUserID {
		return nil
	}
	var kind string
	switch item.Kind {
	case v1.NotificationKind_NOTIFICATION_KIND_MESSAGE_RECEIVED:
		kind = "message_received"
	case v1.NotificationKind_NOTIFICATION_KIND_MENTIONED:
		kind = "mentioned"
	default:
		return nil
	}

	now := d.cfg.Now()
	watched, found, err := d.cfg.Store.GetWatched(ctx, workspaceID, item.ThreadId)
	if err != nil {
		return err
	}

	source := ""
	if found {
		if watched.Status == "muted" || watched.Status == "done" {
			return nil
		}
		source = "watched"
	} else if !d.cfg.WatchedOnly && kind == "mentioned" {
		source = "mention"
	} else {
		return nil
	}

	actorName := d.resolveActorName(ctx, workspaceID, item.ActorUserId)
	threadTitle := ""
	if watched != nil {
		threadTitle = watched.ThreadTitle
	}
	if threadTitle == "" {
		threadTitle = d.resolveThreadTitle(ctx, workspaceID, item.ThreadId)
	}

	reply := PendingReply{
		WorkspaceID:          workspaceID,
		ThreadID:             item.ThreadId,
		MessageID:            item.MessageId,
		NotificationSequence: item.Sequence,
		Kind:                 kind,
		ActorUserID:          item.ActorUserId,
		ActorName:            actorName,
		ThreadTitle:          threadTitle,
		Source:               source,
		DetectedAt:           now.Format(time.RFC3339Nano),
	}
	inserted, err := d.cfg.Store.RecordPendingReply(ctx, reply)
	if err != nil || !inserted {
		return err
	}

	// Suppress desktop alert if snoozed or within per-thread cooldown.
	if watched != nil && watched.IsSnoozed(now) {
		return nil
	}
	if d.cfg.DisableNotify || d.cfg.Notifier == nil {
		return nil
	}
	if !d.reserveOSCooldown(ctx, workspaceID, item.ThreadId, now) {
		return nil
	}
	title, body := FormatOSNotification(reply, watched)
	d.dispatchNotify(ctx, workspaceID, item.ThreadId, item.MessageId, title, body, now)
	return nil
}

// reserveOSCooldown enforces the per-thread alert cooldown synchronously before
// dispatching async OS notifications, preventing burst floods during resync.
func (d *Daemon) reserveOSCooldown(ctx context.Context, workspaceID, threadID string, now time.Time) bool {
	key := workspaceID + "/" + threadID
	d.mu.Lock()
	if last, ok := d.lastOSNotify[key]; ok && !last.IsZero() && now.Sub(last) < osNotifyCooldown {
		d.mu.Unlock()
		return false
	}
	d.mu.Unlock()

	if lastOS, err := d.cfg.Store.LastOSNotifiedAt(ctx, workspaceID, threadID); err == nil && !lastOS.IsZero() && now.Sub(lastOS) < osNotifyCooldown {
		d.mu.Lock()
		if cur := d.lastOSNotify[key]; cur.Before(lastOS) {
			d.lastOSNotify[key] = lastOS
		}
		d.mu.Unlock()
		return false
	}

	d.mu.Lock()
	if last, ok := d.lastOSNotify[key]; ok && !last.IsZero() && now.Sub(last) < osNotifyCooldown {
		d.mu.Unlock()
		return false
	}
	d.lastOSNotify[key] = now
	d.mu.Unlock()
	return true
}

func (d *Daemon) dispatchNotify(ctx context.Context, workspaceID, threadID, messageID, title, body string, at time.Time) {
	runNotify := func() {
		nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyExecTimeout)
		defer cancel()
		if err := d.cfg.Notifier.Notify(nctx, title, body); err != nil {
			d.logf("os notify error: %v", err)
			return
		}
		_ = d.cfg.Store.MarkOSNotified(context.WithoutCancel(ctx), workspaceID, threadID, messageID, at)
	}
	if d.cfg.Once {
		runNotify()
		return
	}
	select {
	case d.notifySem <- struct{}{}:
	case <-time.After(notifyAcquireTimeout):
		d.logf("os notify queue full; dropping desktop alert for thread %s", threadID)
		return
	}
	d.notifyWG.Add(1)
	go func() {
		defer d.notifyWG.Done()
		defer func() { <-d.notifySem }()
		runNotify()
	}()
}

func (d *Daemon) resolveActorName(ctx context.Context, workspaceID, userID string) string {
	if userID == "" || d.cfg.WorkspacesAPI == nil {
		return ""
	}
	d.mu.Lock()
	if m, ok := d.members[workspaceID]; ok {
		if name, ok := m[userID]; ok {
			d.mu.Unlock()
			return name
		}
	}
	d.mu.Unlock()

	res, err := d.cfg.WorkspacesAPI.ListMembers(ctx, bearerReq(d.cfg.Token, &v1.ListMembersRequest{WorkspaceId: workspaceID}))
	if err != nil || res.Msg == nil {
		return ""
	}
	cache := make(map[string]string, len(res.Msg.Members))
	for _, m := range res.Msg.Members {
		if m.UserId != "" && m.DisplayName != "" {
			cache[m.UserId] = m.DisplayName
		}
	}
	d.mu.Lock()
	d.members[workspaceID] = cache
	d.mu.Unlock()
	return cache[userID]
}

func (d *Daemon) resolveThreadTitle(ctx context.Context, workspaceID, threadID string) string {
	if threadID == "" || d.cfg.Threads == nil {
		return ""
	}
	key := workspaceID + "/" + threadID
	d.mu.Lock()
	if t, ok := d.titles[key]; ok {
		d.mu.Unlock()
		return t
	}
	d.mu.Unlock()

	res, err := d.cfg.Threads.GetThread(ctx, bearerReq(d.cfg.Token, &v1.GetThreadRequest{
		WorkspaceId: workspaceID,
		ThreadId:    threadID,
	}))
	if err != nil || res.Msg == nil || res.Msg.Thread == nil {
		return ""
	}
	title := res.Msg.Thread.Title
	d.mu.Lock()
	d.titles[key] = title
	d.mu.Unlock()
	return title
}

func bearerReq[T any](token string, msg *T) *connect.Request[T] {
	req := connect.NewRequest(msg)
	if token != "" {
		req.Header().Set("Authorization", "Bearer "+token)
	}
	return req
}

func (d *Daemon) logf(format string, args ...any) {
	if d.cfg.Log != nil {
		_, _ = fmt.Fprintf(d.cfg.Log, "[syntra-watch] "+format+"\n", args...)
	}
}
