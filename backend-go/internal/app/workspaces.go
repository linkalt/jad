package app

import (
	"context"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
)

// Workspaces lists the workspaces of the workspace layout for /api/workspaces: every listed
// one, served or skipped (with why), the start workspace first, as the last load of the layout
// found them (after the check for a changed layout). Outside the workspace layout the list is
// empty. The local admin API sees every workspace by design (design §6).
func (r *Resolver) Workspaces(ctx context.Context) ([]httpapi.WorkspaceInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.maybeRefreshLayout()
	return workspaceInfos(r.currentSnapshot().workspaces), nil
}

func workspaceInfos(workspaces []sessionfs.Workspace) []httpapi.WorkspaceInfo {
	infos := make([]httpapi.WorkspaceInfo, 0, len(workspaces))
	for _, workspace := range workspaces {
		infos = append(infos, workspaceInfo(workspace))
	}
	return infos
}

func workspaceInfo(workspace sessionfs.Workspace) httpapi.WorkspaceInfo {
	return httpapi.WorkspaceInfo{ID: workspace.ID, Label: workspace.Label, Directory: workspace.Directory, Start: workspace.Start, Unavailable: workspace.Unavailable}
}
