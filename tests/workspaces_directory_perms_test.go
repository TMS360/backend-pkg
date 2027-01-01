package tests

import (
	"strings"
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DEV-3968 — People directory permissions under the workspaces module.

func TestDEV3968_WorkspacesDirectoryPerms_ViewCannotEdit(t *testing.T) {
	held := []string{string(enums.PermWorkspacesDirectoryView)}

	assert.True(t, middleware.HasPermission(held, string(enums.PermWorkspacesDirectoryView)),
		"view satisfies workspaces.directory.view")
	assert.False(t, middleware.HasPermission(held, string(enums.PermWorkspacesDirectoryEdit)),
		"view alone must not satisfy workspaces.directory.edit")
}

func TestDEV3968_WorkspacesDirectoryPerms_ModuleImpliesBoth(t *testing.T) {
	module := []string{"workspaces"}
	for _, leaf := range []enums.UserPermissionEnum{
		enums.PermWorkspacesDirectoryView,
		enums.PermWorkspacesDirectoryEdit,
	} {
		assert.Truef(t, middleware.HasPermission(module, string(leaf)),
			"granting workspaces module implies %q", leaf)
	}
}

func TestDEV3968_WorkspacesDirectoryPerms_ShapeAndCatalog(t *testing.T) {
	for _, leaf := range []enums.UserPermissionEnum{
		enums.PermWorkspacesDirectoryView,
		enums.PermWorkspacesDirectoryEdit,
	} {
		code := string(leaf)
		assert.True(t, enums.IsValidPermissionCode(code), "%q must be grantable", code)
		parts := strings.Split(code, ".")
		require.Len(t, parts, 3)
		assert.Equal(t, "workspaces", parts[0])
		assert.Equal(t, "directory", parts[1])
	}
	assert.True(t, enums.IsValidPermissionCode("workspaces.directory"))

	var found bool
	for _, e := range enums.PermissionCatalog {
		if e.Code == "workspaces.directory" {
			found = true
			assert.Equal(t, "workspaces", e.ParentCode)
			assert.Equal(t, "People directory", e.Label)
			assert.Equal(t, []string{"view", "edit"}, e.Actions)
		}
	}
	assert.True(t, found, "PermissionCatalog must contain workspaces.directory")
}
