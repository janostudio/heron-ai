package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// A virtual path is served from the binary. The workspace root here is empty,
// which is the point: a built-in definition must be readable with nothing
// installed in the tree.
func TestReadBuiltinSkillVirtualPath(t *testing.T) {
	service, err := NewLocal(t.TempDir())
	require.NoError(t, err)

	read, err := service.Read(context.Background(), ReadRequest{Path: "heron://skills/heron-meta/SKILL.md"})
	require.NoError(t, err)
	require.Contains(t, read.Content, "heron-meta")
	require.NotEmpty(t, read.Revision)
	require.Equal(t, "heron://skills/heron-meta/SKILL.md", read.Operation.Path)
	require.Equal(t, "read", read.Operation.Kind)

	// A reference file is reachable by the same rule, because a Skill body
	// points at its own references by relative path.
	nested, err := service.Read(context.Background(), ReadRequest{
		Path: "heron://skills/heron-meta/references/tune.md",
	})
	require.NoError(t, err)
	require.Contains(t, nested.Content, "指标")
}

// The caller's path restriction exists to keep one owner's private tree away
// from another caller. Built-in text has no owner, so the restriction must not
// make it unreadable.
func TestReadBuiltinSkillIgnoresPathRestriction(t *testing.T) {
	service, err := NewLocal(t.TempDir())
	require.NoError(t, err)

	restriction := Restriction{Denied: []string{".agents/agents", ".agents/teams", ".agents/data"}}
	read, err := service.Read(context.Background(), ReadRequest{
		Path:     "heron://skills/heron-ai-config/SKILL.md",
		Restrict: restriction,
	})
	require.NoError(t, err)
	require.NotEmpty(t, read.Content)
}

func TestReadBuiltinSkillRejectsUnknownAndEscapingPaths(t *testing.T) {
	service, err := NewLocal(t.TempDir())
	require.NoError(t, err)

	_, err = service.Read(context.Background(), ReadRequest{Path: "heron://skills/no-such-skill/SKILL.md"})
	require.ErrorIs(t, err, ErrFileNotFound)

	// The scheme documents one tree. A path that climbs out of it is treated as
	// an ordinary workspace path — and answers with the same not-found a caller
	// without access would see, rather than confirming what exists elsewhere.
	_, err = service.Read(context.Background(), ReadRequest{Path: "heron://skills/../agents/meta/AGENT.md"})
	require.ErrorIs(t, err, ErrFileNotFound)
}

func TestReadBuiltinSkillHonoursLineWindow(t *testing.T) {
	service, err := NewLocal(t.TempDir())
	require.NoError(t, err)

	window, err := service.Read(context.Background(), ReadRequest{
		Path:      "heron://skills/heron-meta/SKILL.md",
		LineStart: 1,
		LineEnd:   3,
	})
	require.NoError(t, err)
	require.Equal(t, 1, window.LineStart)
	require.LessOrEqual(t, window.LineEnd, 3)
	require.Greater(t, window.TotalLines, window.LineEnd)
}
