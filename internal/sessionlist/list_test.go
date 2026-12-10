package sessionlist

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// writeSession materializes one session directory under root/.agents/data/sessions.
func writeSession(t *testing.T, root, id string, flowLines, teamLines []string) {
	t.Helper()
	dir := filepath.Join(root, SessionsDir, id)
	require.NoError(t, os.MkdirAll(dir, 0755))
	writeLines(t, filepath.Join(dir, "flow.jsonl"), flowLines)
	if teamLines != nil {
		writeLines(t, filepath.Join(dir, "team.jsonl"), teamLines)
	}
}

func writeLines(t *testing.T, path string, lines []string) {
	t.Helper()
	content := ""
	for _, line := range lines {
		content += line + "\n"
	}
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
}

func TestListEmptyDirectory(t *testing.T) {
	root := t.TempDir()
	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	assert.Empty(t, sessions)
}

func TestListMissingDirectoryIsNotAnError(t *testing.T) {
	sessions, err := List(storage.NewFileStore(t.TempDir()), SessionsDir)
	require.NoError(t, err)
	assert.Empty(t, sessions)
}

func TestListSummarizesSession(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_abc", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_abc","flow_id":"default","status":"created","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"hello world"}}`,
		`{"seq":3,"type":"session.turn.started","created_at":"2026-10-09T09:01:00Z","payload":{"input":"second"}}`,
		`{"seq":4,"type":"session.turn.ended","created_at":"2026-10-09T09:02:00Z","payload":{}}`,
	}, []string{
		`{"seq":1,"type":"session.agent_turn.completed","payload":{"call_result":{"Usage":{"prompt_tokens":100,"total_tokens":120}}}}`,
		`{"seq":2,"type":"session.agent_turn.completed","payload":{"call_result":{"Usage":{"prompt_tokens":200,"total_tokens":230}}}}`,
	})

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)

	s := sessions[0]
	assert.Equal(t, "fs_abc", s.ID)
	assert.Equal(t, "hello world", s.Title)
	assert.Equal(t, 2, s.Turns)
	assert.Equal(t, int64(350), s.Tokens)
	assert.Equal(t, StateDone, s.State, "a turn that ended with nobody to wait for is at rest")
	assert.Equal(t, time.Date(2026, 10, 9, 9, 2, 0, 0, time.UTC), s.UpdatedAt.UTC())
}

// A tool-resume turn is a FlowTurn too, but the row counts what the user sent.
func TestListCountsUserTurnsOnly(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_turns", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_turns","flow_id":"default","status":"idle","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"查主分支","turn":{"id":"ft_1","origin":"user","input":"查主分支"}}}`,
		`{"seq":3,"type":"session.turn.ended","created_at":"2026-10-09T09:00:02Z","payload":{"origin":"user","intermediate":true}}`,
		`{"seq":4,"type":"session.turn.started","created_at":"2026-10-09T09:00:03Z","payload":{"turn":{"id":"ft_2","origin":"tool"}}}`,
		`{"seq":5,"type":"session.turn.ended","created_at":"2026-10-09T09:00:04Z","payload":{"origin":"tool"}}`,
	}, nil)

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, 1, sessions[0].Turns)
	assert.Equal(t, "查主分支", sessions[0].Title)
}

func TestListMarksRunningSessionActive(t *testing.T) {
	root := t.TempDir()
	// A turn in flight: session.turn.started with no terminal/waiting event after.
	writeSession(t, root, "fs_run", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_run","flow_id":"default","status":"running","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"in flight"}}`,
	}, nil)

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, StateRunning, sessions[0].State, "a turn with no terminal event is still running")
}

func TestListNotActiveAfterWaitingInput(t *testing.T) {
	root := t.TempDir()
	// Even though the last session.updated still says "running" (the engine
	// never rewrites it), session.turn.idle means the turn is at rest.
	writeSession(t, root, "fs_idle", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_idle","flow_id":"default","status":"created","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.updated","created_at":"2026-10-09T09:00:01Z","payload":{"session":{"id":"fs_idle","flow_id":"default","status":"running","updated_at":"2026-10-09T09:00:01Z"}}}`,
		`{"seq":3,"type":"session.turn.started","created_at":"2026-10-09T09:00:02Z","payload":{"input":"done"}}`,
		`{"seq":4,"type":"session.turn.ended","created_at":"2026-10-09T09:00:03Z","payload":{}}`,
	}, nil)

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, StateDone, sessions[0].State, "a turn that ended awaiting nobody is at rest")
}

func TestListStateWaitingForApproval(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_approval", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_approval","status":"running"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"ship it"}}`,
		`{"seq":3,"type":"session.turn.ended","created_at":"2026-10-09T09:00:02Z","payload":{"awaiting":"approval"}}`,
	}, nil)

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, StateWaiting, sessions[0].State, "approval is the reader's decision")
}

func TestListStateWaitingForQuestion(t *testing.T) {
	root := t.TempDir()
	// The Flow turn ended awaiting the user, which is also how an ordinary turn
	// ends; the open question is what makes this row "waiting", not "done".
	writeSession(t, root, "fs_question", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_question","status":"running"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"release"}}`,
		`{"seq":3,"type":"session.agent_turn.idle","created_at":"2026-10-09T09:00:02Z","payload":{"call_result":{"status":"waiting_input","checkpoint":{"pending_input":{"question":"which repo?"}}}}}`,
		`{"seq":4,"type":"session.turn.ended","created_at":"2026-10-09T09:00:03Z","payload":{"awaiting":"user"}}`,
	}, nil)

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, StateWaiting, sessions[0].State, "an unanswered question is waiting on a person")
}

func TestListStateDoneAfterOrdinaryTurn(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_done", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_done","status":"running"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"hi"}}`,
		`{"seq":3,"type":"session.turn.ended","created_at":"2026-10-09T09:00:02Z","payload":{"awaiting":"user"}}`,
	}, nil)

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, StateDone, sessions[0].State,
		"every turn ends awaiting a user; that is at rest, not activity")
}

func TestListSkipsCorruptLines(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_bad", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_bad","status":"waiting_input","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{ this is not json`,
		`{"seq":3,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"survives"}}`,
	}, []string{
		`{"seq":1,"type":"session.agent_turn.completed","payload":{"call_result":{"Usage":{"total_tokens":10}}}}`,
		`garbage`,
	})

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1, "a corrupt line must not hide the session")
	assert.Equal(t, "survives", sessions[0].Title)
	assert.Equal(t, 1, sessions[0].Turns)
	assert.Equal(t, int64(10), sessions[0].Tokens)
}

func TestListTruncatesLongTitle(t *testing.T) {
	root := t.TempDir()
	long := "先确认当前分支，然后需要切换到 feat/134 分支之后再重新构建整个项目并跑一遍完整的测试套件确认没有回归问题然后提交代码"
	writeSession(t, root, "fs_long", []string{
		`{"seq":1,"type":"session.created","created_at":"2026-10-09T09:00:00Z","payload":{"session":{"id":"fs_long","status":"waiting_input","updated_at":"2026-10-09T09:00:00Z"}}}`,
		`{"seq":2,"type":"session.turn.started","created_at":"2026-10-09T09:00:01Z","payload":{"input":"` + long + `"}}`,
	}, nil)

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	title := sessions[0].Title
	assert.True(t, len([]rune(title)) <= TitleMaxRunes+1, "title should be truncated, got %d runes", len([]rune(title)))
	assert.True(t, len([]rune(title)) < len([]rune(long)))
}

func TestListSkipsNonSessionEntries(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, SessionsDir), 0755))
	// A stray file (not a directory) must not become a session.
	require.NoError(t, os.WriteFile(filepath.Join(root, SessionsDir, "README.md"), []byte("x"), 0644))
	// An empty directory (no flow.jsonl) lists to no children -> skipped.
	require.NoError(t, os.MkdirAll(filepath.Join(root, SessionsDir, "empty"), 0755))

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	assert.Empty(t, sessions)
}

func TestListSortsByUpdatedAtDescending(t *testing.T) {
	root := t.TempDir()
	mk := func(id, ts string) {
		writeSession(t, root, id, []string{
			`{"seq":1,"type":"session.created","created_at":"` + ts + `","payload":{"session":{"id":"` + id + `","status":"waiting_input","updated_at":"` + ts + `"}}}`,
		}, nil)
	}
	mk("old", "2026-10-01T00:00:00Z")
	mk("new", "2026-10-09T00:00:00Z")
	mk("mid", "2026-10-05T00:00:00Z")

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 3)
	assert.Equal(t, []string{"new", "mid", "old"}, []string{sessions[0].ID, sessions[1].ID, sessions[2].ID})
}

// 来源信息随 session.created 事件落盘，列表要能读出来：页面靠它区别人在
// 什么入口发起的对话，以及与平台侧会话的对应关系。
func TestListExposesSessionSource(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_test_session", []string{
		`{"seq":1,"type":"session.created","flow_session_id":"fs_test_session",` +
			`"created_at":"2026-01-01T00:00:00Z","payload":{"session":{` +
			`"id":"fs_test_session","flow_id":"default","status":"created",` +
			`"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z",` +
			`"source":"im:wecom:a9479f3c","source_ref":"oc_chat|user:u1"}}}`,
	}, nil)

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, "im:wecom:a9479f3c", sessions[0].Source)
	assert.Equal(t, "oc_chat|user:u1", sessions[0].SourceRef)
}

// 没有来源的会话（CLI / 页面创建、或旧数据）保持为空，页面据此不渲染标签。
func TestListWithoutSource(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "fs_plain_session", []string{
		`{"seq":1,"type":"session.created","flow_session_id":"fs_plain_session",` +
			`"created_at":"2026-01-01T00:00:00Z","payload":{"session":{` +
			`"id":"fs_plain_session","flow_id":"default","status":"created",` +
			`"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}}`,
	}, nil)

	sessions, err := List(storage.NewFileStore(root), SessionsDir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Empty(t, sessions[0].Source)
	assert.Empty(t, sessions[0].SourceRef)
}
