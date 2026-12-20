package backend

import (
	"github.com/hackafterdark/phosphor/internal/proto"
	"github.com/hackafterdark/phosphor/pkg/permission"
)

// GrantPermission grants, denies, or persistently grants a permission
// request. The returned bool reports whether this call resolved the
// pending request (true) or found it already resolved by a previous
// caller (false). A false return is not an error.
func (b *Backend) GrantPermission(workspaceID string, req proto.PermissionGrant) (bool, error) {
	ws, err := b.GetWorkspace(workspaceID)
	if err != nil {
		return false, err
	}

	perm := permission.PermissionRequest{
		ID:          req.Permission.ID,
		SessionID:   req.Permission.SessionID,
		ToolCallID:  req.Permission.ToolCallID,
		ToolName:    req.Permission.ToolName,
		Description: req.Permission.Description,
		Action:      req.Permission.Action,
		Params:      req.Permission.Params,
		Path:        req.Permission.Path,
	}

	switch req.Action {
	case proto.PermissionAllow:
		return ws.Permissions.Grant(perm), nil
	case proto.PermissionAllowForSession:
		return ws.Permissions.GrantPersistent(perm), nil
	case proto.PermissionDeny:
		return ws.Permissions.Deny(perm), nil
	default:
		return false, ErrInvalidPermissionAction
	}
}

// SetPermissionsSkip sets whether permission prompts are skipped.
func (b *Backend) SetPermissionsSkip(workspaceID string, skip bool) error {
	ws, err := b.GetWorkspace(workspaceID)
	if err != nil {
		return err
	}

	ws.Permissions.SetSkipRequests(skip)
	return nil
}

// GetPermissionsSkip returns whether permission prompts are skipped.
func (b *Backend) GetPermissionsSkip(workspaceID string) (bool, error) {
	ws, err := b.GetWorkspace(workspaceID)
	if err != nil {
		return false, err
	}

	return ws.Permissions.SkipRequests(), nil
}

// GetPendingPermissions returns the permission request(s) currently waiting
// for a decision in the given workspace. Returns an empty (non-nil) slice
// when nothing is pending. Uses a type assertion because the ability to
// report pending state is optional on permission.Service.
func (b *Backend) GetPendingPermissions(workspaceID string) ([]proto.PermissionRequest, error) {
	ws, err := b.GetWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}

	q, ok := ws.Permissions.(permission.PendingQuerier)
	if !ok {
		return []proto.PermissionRequest{}, nil
	}

	active := q.ActiveRequest()
	if active == nil {
		return []proto.PermissionRequest{}, nil
	}

	return []proto.PermissionRequest{
		{
			ID:          active.ID,
			SessionID:   active.SessionID,
			ToolCallID:  active.ToolCallID,
			ToolName:    active.ToolName,
			Description: active.Description,
			Action:      active.Action,
			Params:      active.Params,
			Path:        active.Path,
		},
	}, nil
}
