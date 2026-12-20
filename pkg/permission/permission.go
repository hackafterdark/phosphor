package permission

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/hackafterdark/phosphor/pkg/csync"
	"github.com/hackafterdark/phosphor/pkg/pubsub"
)

// Option customizes a permission service at construction.
type Option func(*permissionService)

// WithYoloDisabled pins YOLO mode off: any skip state present at
// construction is dropped and SetSkipRequests(true) is refused (and
// logged) for the life of the service. It backs the operator-only
// security.disable_yolo floor, so neither --yolo, ctrl+y, nor a headless
// client can re-enable blanket permission skipping.
func WithYoloDisabled() Option {
	return func(s *permissionService) { s.yoloDisabled = true }
}

// hookApprovalKey is the unexported context key used to mark a tool call as
// pre-approved by a PreToolUse hook. The value is the tool call ID so an
// approval can't be reused across calls that happen to share a context.
type hookApprovalKey struct{}

// WithHookApproval returns a context that marks the given tool call ID as
// pre-approved by a hook. When the permission service sees a matching
// request it short-circuits the normal prompt and grants immediately.
func WithHookApproval(ctx context.Context, toolCallID string) context.Context {
	return context.WithValue(ctx, hookApprovalKey{}, toolCallID)
}

// hookApproved reports whether the context carries a hook approval for the
// given tool call ID.
func hookApproved(ctx context.Context, toolCallID string) bool {
	if toolCallID == "" {
		return false
	}
	v, _ := ctx.Value(hookApprovalKey{}).(string)
	return v == toolCallID
}

type CreatePermissionRequest struct {
	SessionID   string `json:"session_id"`
	ToolCallID  string `json:"tool_call_id"`
	ToolName    string `json:"tool_name"`
	Description string `json:"description"`
	Action      string `json:"action"`
	Params      any    `json:"params"`
	Path        string `json:"path"`
}

type PermissionNotification struct {
	ToolCallID string `json:"tool_call_id"`
	Granted    bool   `json:"granted"`
	Denied     bool   `json:"denied"`
	// RequestID is the ID of the request that was resolved. It is empty
	// for shortcut grants (allowlists, hooks, session caches) that never
	// opened a prompt; dialogs must only react to notifications that
	// carry their own request ID.
	RequestID string `json:"request_id,omitempty"`
}

type PermissionRequest struct {
	ID          string `json:"id"`
	SessionID   string `json:"session_id"`
	ToolCallID  string `json:"tool_call_id"`
	ToolName    string `json:"tool_name"`
	Description string `json:"description"`
	Action      string `json:"action"`
	Params      any    `json:"params"`
	Path        string `json:"path"`
}

type Service interface {
	pubsub.Subscriber[PermissionRequest]
	// GrantPersistent grants a permission request and remembers the grant
	// for the session. It returns true if this call actually resolved the
	// pending request; false if the request had already been resolved
	// (e.g., by another concurrent caller) or is unknown.
	GrantPersistent(permission PermissionRequest) bool
	// Grant grants a permission request. It returns true if this call
	// actually resolved the pending request; false if the request had
	// already been resolved or is unknown.
	Grant(permission PermissionRequest) bool
	// Deny denies a permission request. It returns true if this call
	// actually resolved the pending request; false if the request had
	// already been resolved or is unknown.
	Deny(permission PermissionRequest) bool
	Request(ctx context.Context, opts CreatePermissionRequest) (bool, error)
	// BypassShortcuts is Request for security-critical grants: it ignores
	// YOLO mode, tool allowlists, hook pre-approvals, auto-approved
	// sessions, and session permission caches, and always asks the user.
	// Callers use it where the normal shortcuts would silently grant
	// something the user has not seen (e.g. sandbox escalation).
	BypassShortcuts(ctx context.Context, opts CreatePermissionRequest) (bool, error)
	AutoApproveSession(sessionID string)
	SetSkipRequests(skip bool)
	SkipRequests() bool
	// SetNonInteractive marks the service as headless: with no UI or
	// client attached to resolve prompts, request() fails closed
	// (denies) instead of blocking forever on respCh.
	SetNonInteractive(nonInteractive bool)
	// IsNonInteractive reports whether the service was marked headless.
	// Callers use it to relax interactive guards (e.g. the retry-loop
	// budget) when no human can steer the session.
	IsNonInteractive() bool
	SubscribeNotifications(ctx context.Context) <-chan pubsub.Event[PermissionNotification]
}

// PendingQuerier is an optional interface for permission services that can
// report the request(s) currently awaiting a user decision. Implemented by
// permissionService; callers type-assert to it. Keeping it separate from
// Service avoids forcing every mock/tool to implement it.
type PendingQuerier interface {
	// ActiveRequest returns a copy of the permission request that is
	// currently waiting for a decision, or nil if none is pending.
	ActiveRequest() *PermissionRequest
}

// PermissionKey is a composite key for session permission lookups.
type PermissionKey struct {
	SessionID string
	ToolName  string
	Action    string
	Path      string
}

type permissionService struct {
	*pubsub.Broker[PermissionRequest]

	notificationBroker    *pubsub.Broker[PermissionNotification]
	workingDir            string
	sessionPermissions    *csync.Map[PermissionKey, bool]
	pendingRequests       *csync.Map[string, chan bool]
	autoApproveSessions   map[string]bool
	autoApproveSessionsMu sync.RWMutex
	skip                  atomic.Bool
	nonInteractive        atomic.Bool
	allowedTools          []string
	allowCmdEntries       map[string][][]string
	yoloDisabled          bool

	// used to make sure we only process one request at a time
	requestMu       sync.Mutex
	activeRequest   *PermissionRequest
	activeRequestMu sync.Mutex
}

// resolve atomically removes the pending request entry for the given
// permission and, if it was still pending, publishes exactly one
// PermissionNotification and forwards the outcome to the waiter on
// respCh. It returns true if this call resolved the request, false if
// it had already been resolved (e.g., by another concurrent caller) or
// the request ID is unknown.
//
// If onResolve is non-nil it runs after the pending entry has been
// taken but before the notification is published or the waiter is
// unblocked. This lets GrantPersistent record the session permission
// only when it actually wins the race, so a losing GrantPersistent
// that lost to a Deny does not leak an auto-approve entry.
//
// All three public resolution methods (Grant, GrantPersistent, Deny)
// route through this helper so multi-subscriber UIs can race safely:
// the first caller wins, the rest become no-ops.
func (s *permissionService) resolve(permission PermissionRequest, granted, denied bool, onResolve func()) bool {
	respCh, ok := s.pendingRequests.Take(permission.ID)
	if !ok {
		return false
	}

	if onResolve != nil {
		onResolve()
	}

	s.notificationBroker.Publish(pubsub.CreatedEvent, PermissionNotification{
		ToolCallID: permission.ToolCallID,
		Granted:    granted,
		Denied:     denied,
		RequestID:  permission.ID,
	})

	// respCh is buffered (cap 1) and only ever has at most one sender
	// per request because Take removes the entry under the map lock,
	// so this send never blocks.
	respCh <- granted

	s.clearActiveRequest(permission.ID)
	return true
}

func (s *permissionService) GrantPersistent(permission PermissionRequest) bool {
	// Record the persistent grant only if this call wins the
	// pending-request race. Otherwise a losing GrantPersistent that
	// lost to a Deny would still leave an auto-approve entry behind,
	// silently flipping later denied calls to allowed.
	return s.resolve(permission, true, false, func() {
		s.sessionPermissions.Set(PermissionKey{
			SessionID: permission.SessionID,
			ToolName:  permission.ToolName,
			Action:    permission.Action,
			Path:      permission.Path,
		}, true)
	})
}

func (s *permissionService) Grant(permission PermissionRequest) bool {
	return s.resolve(permission, true, false, nil)
}

func (s *permissionService) Deny(permission PermissionRequest) bool {
	return s.resolve(permission, false, true, nil)
}

func (s *permissionService) Request(ctx context.Context, opts CreatePermissionRequest) (bool, error) {
	if s.skip.Load() {
		return true, nil
	}

	// Check if the tool/action combination is in the allowlist
	commandKey := opts.ToolName + ":" + opts.Action
	if slices.Contains(s.allowedTools, commandKey) || slices.Contains(s.allowedTools, opts.ToolName) {
		return true, nil
	}

	// permissions.allow_commands: a shell command whose every program is
	// allowlisted runs without a prompt. The gate is argv-verified via the
	// shell parser, and the sandbox, pathguard, and escalation paths keep
	// their own checks — this shortcut only silences the permission prompt.
	if len(s.allowCmdEntries) > 0 {
		if carrier, ok := opts.Params.(CommandCarrier); ok {
			if commandMatchesAllowlist(carrier.CommandText(), s.allowCmdEntries) {
				s.notificationBroker.Publish(pubsub.CreatedEvent, PermissionNotification{
					ToolCallID: opts.ToolCallID,
					Granted:    true,
				})
				return true, nil
			}
		}
	}

	// A PreToolUse hook that returned decision=allow stamps the context
	// with the tool call ID. Treat that as a pre-approval and skip the
	// prompt entirely. We still publish a granted notification so the UI
	// and audit subscribers see the outcome.
	if hookApproved(ctx, opts.ToolCallID) {
		s.notificationBroker.Publish(pubsub.CreatedEvent, PermissionNotification{
			ToolCallID: opts.ToolCallID,
			Granted:    true,
		})
		return true, nil
	}

	s.autoApproveSessionsMu.RLock()
	autoApprove := s.autoApproveSessions[opts.SessionID]
	s.autoApproveSessionsMu.RUnlock()

	if autoApprove {
		s.notificationBroker.Publish(pubsub.CreatedEvent, PermissionNotification{
			ToolCallID: opts.ToolCallID,
			Granted:    true,
		})
		return true, nil
	}

	fileInfo, err := os.Stat(opts.Path)
	dir := opts.Path
	if err == nil {
		if fileInfo.IsDir() {
			dir = opts.Path
		} else {
			dir = filepath.Dir(opts.Path)
		}
	}

	if dir == "." {
		dir = s.workingDir
	}

	if _, ok := s.sessionPermissions.Get(PermissionKey{
		SessionID: opts.SessionID,
		ToolName:  opts.ToolName,
		Action:    opts.Action,
		Path:      dir,
	}); ok {
		s.notificationBroker.Publish(pubsub.CreatedEvent, PermissionNotification{
			ToolCallID: opts.ToolCallID,
			Granted:    true,
		})
		return true, nil
	}

	return s.request(ctx, opts, dir)
}

// BypassShortcuts prompts the user even when YOLO mode, allowlists, hook
// pre-approvals, auto-approved sessions, or session permission caches would
// normally grant the request. The prompt is explicit and per-request; a
// session-wide auto-approve (GrantPersistent) must never silence it.
func (s *permissionService) BypassShortcuts(ctx context.Context, opts CreatePermissionRequest) (bool, error) {
	fileInfo, err := os.Stat(opts.Path)
	dir := opts.Path
	if err == nil {
		if fileInfo.IsDir() {
			dir = opts.Path
		} else {
			dir = filepath.Dir(opts.Path)
		}
	}

	if dir == "." {
		dir = s.workingDir
	}

	return s.request(ctx, opts, dir)
}

// request publishes the prompt and waits for the user's verdict. Callers
// have already resolved the effective directory; this is the shared tail of
// Request and BypassShortcuts.
func (s *permissionService) request(ctx context.Context, opts CreatePermissionRequest, dir string) (bool, error) {
	// Fail closed in headless mode: no subscriber exists to resolve
	// respCh, so waiting here would deadlock the agent (e.g. sandbox
	// escalation prompts during `phosphor run`). Auto-grant shortcuts
	// (skip, allowlists, hook approvals, session caches) have already
	// run in Request before we get here; anything that reaches this
	// point in non-interactive mode is denied rather than prompted.
	if s.nonInteractive.Load() {
		s.notificationBroker.Publish(pubsub.CreatedEvent, PermissionNotification{
			ToolCallID: opts.ToolCallID,
			Denied:     true,
		})
		slog.Warn(
			"Denying permission prompt in non-interactive mode: no UI subscriber attached",
			"tool", opts.ToolName,
			"action", opts.Action,
		)
		return false, nil
	}

	s.requestMu.Lock()
	defer s.requestMu.Unlock()

	// tell the UI that a permission was requested
	s.notificationBroker.Publish(pubsub.CreatedEvent, PermissionNotification{
		ToolCallID: opts.ToolCallID,
	})

	permission := PermissionRequest{
		ID:          uuid.New().String(),
		Path:        dir,
		SessionID:   opts.SessionID,
		ToolCallID:  opts.ToolCallID,
		ToolName:    opts.ToolName,
		Description: opts.Description,
		Action:      opts.Action,
		Params:      opts.Params,
	}

	respCh := make(chan bool, 1)
	s.pendingRequests.Set(permission.ID, respCh)
	defer s.pendingRequests.Del(permission.ID)

	s.activeRequestMu.Lock()
	s.activeRequest = &permission
	s.activeRequestMu.Unlock()

	// Publish the request
	s.Publish(pubsub.CreatedEvent, permission)

	select {
	case <-ctx.Done():
		s.clearActiveRequest(permission.ID)
		return false, ctx.Err()
	case granted := <-respCh:
		s.clearActiveRequest(permission.ID)
		return granted, nil
	}
}

// clearActiveRequest removes the active request slot if it still holds the
// given ID. It is a no-op when the slot is empty or has already been replaced.
func (s *permissionService) clearActiveRequest(id string) {
	s.activeRequestMu.Lock()
	if s.activeRequest != nil && s.activeRequest.ID == id {
		s.activeRequest = nil
	}
	s.activeRequestMu.Unlock()
}

// ActiveRequest implements PendingQuerier. It returns a shallow copy of the
// current active request so callers can't observe mid-flight mutation, or
// nil when nothing is pending.
func (s *permissionService) ActiveRequest() *PermissionRequest {
	s.activeRequestMu.Lock()
	defer s.activeRequestMu.Unlock()
	if s.activeRequest == nil {
		return nil
	}
	req := *s.activeRequest
	return &req
}

func (s *permissionService) AutoApproveSession(sessionID string) {
	s.autoApproveSessionsMu.Lock()
	s.autoApproveSessions[sessionID] = true
	s.autoApproveSessionsMu.Unlock()
}

func (s *permissionService) SubscribeNotifications(ctx context.Context) <-chan pubsub.Event[PermissionNotification] {
	return s.notificationBroker.Subscribe(ctx)
}

func (s *permissionService) SetSkipRequests(skip bool) {
	if skip && s.yoloDisabled {
		slog.Warn("Ignoring yolo mode request: pinned off by security.disable_yolo")
		return
	}
	s.skip.Store(skip)
}

func (s *permissionService) SkipRequests() bool {
	return s.skip.Load()
}

func (s *permissionService) SetNonInteractive(nonInteractive bool) {
	s.nonInteractive.Store(nonInteractive)
}

func (s *permissionService) IsNonInteractive() bool {
	return s.nonInteractive.Load()
}

func NewPermissionService(workingDir string, skip bool, allowedTools []string, allowCommands []string, opts ...Option) Service {
	svc := &permissionService{
		Broker:              pubsub.NewBroker[PermissionRequest](),
		notificationBroker:  pubsub.NewBroker[PermissionNotification](),
		workingDir:          workingDir,
		sessionPermissions:  csync.NewMap[PermissionKey, bool](),
		autoApproveSessions: make(map[string]bool),
		allowedTools:        allowedTools,
		allowCmdEntries:     parseAllowEntries(allowCommands),
		pendingRequests:     csync.NewMap[string, chan bool](),
	}
	for _, opt := range opts {
		opt(svc)
	}
	if svc.yoloDisabled && skip {
		slog.Warn("Dropping yolo mode requested at startup: pinned off by security.disable_yolo")
		skip = false
	}
	svc.skip.Store(skip)
	return svc
}
