package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestGCRunDryRunAndApply(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	files := storage.NewFileStore(".")
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	writeSessionFile := func(id, created string) {
		dir := sessionlist.SessionsDir + "/" + id
		require.NoError(t, files.Write(dir+"/flow.jsonl", []byte(
			`{"seq":1,"type":"session.created","created_at":"`+created+`","payload":{"session":{"id":"`+id+`","flow_id":"default","status":"idle","updated_at":"`+created+`"}}}`+"\n"+
				`{"seq":2,"type":"session.turn.started","created_at":"`+created+`","payload":{"input":"hello"}}`+"\n")))
	}
	writeSessionFile("fs_old_archived", "2026-01-01T00:00:00Z")
	writeSessionFile("fs_active", "2026-12-20T00:00:00Z")
	require.NoError(t, files.Write(sessionlist.SessionsDir+"/fs_old_archived/"+sessionlist.ArchiveMarker, []byte("2026-01-02T00:00:00Z\n")))
	_, err := sessionlist.ReindexSessions(files, sessionlist.SessionsDir)
	require.NoError(t, err)

	checkpoints := agent.NewFileCheckpointStore(files)
	require.NoError(t, checkpoints.Save(ctx, types.AgentCheckpoint{ID: "old-session", FlowSessionID: "fs_old_archived", Status: types.TurnRunning, UpdatedAt: now}))
	require.NoError(t, checkpoints.Save(ctx, types.AgentCheckpoint{ID: "active-old", FlowSessionID: "fs_active", Status: types.TurnRunning, UpdatedAt: now.AddDate(0, 0, -8)}))
	require.NoError(t, checkpoints.Save(ctx, types.AgentCheckpoint{ID: "active-waiting", FlowSessionID: "fs_active", Status: types.TurnWaitingInput, UpdatedAt: now.AddDate(0, 0, -8)}))

	transcripts := agent.NewFileTranscriptStore(files)
	require.NoError(t, transcripts.Save(ctx, types.AgentTranscript{ID: "fs_old_archived:team:call"}))
	require.NoError(t, transcripts.Save(ctx, types.AgentTranscript{ID: "fs_active:team:call"}))

	tasks := agent.NewFileToolTaskStore(files)
	require.NoError(t, tasks.Save(ctx, types.ToolTask{ID: "active-old-task", FlowSessionID: "fs_active", Status: types.ToolTaskCompleted, UpdatedAt: now.AddDate(0, 0, -8)}))
	require.NoError(t, tasks.Save(ctx, types.ToolTask{ID: "active-running-task", FlowSessionID: "fs_active", Status: types.ToolTaskRunning, UpdatedAt: now.AddDate(0, 0, -8)}))

	opts := gcOptions{apply: false, checkpointDays: 7, taskDays: 7, searchDays: 30, sessionDays: 30, tmpDays: 7, cacheDays: 30}
	var dry bytes.Buffer
	require.NoError(t, gcRun(ctx, files, opts, now, &dry))
	require.True(t, files.Exists(sessionlist.SessionsDir+"/fs_old_archived/flow.jsonl"), "dry run deletes nothing")
	_, err = checkpoints.Load(ctx, "old-session")
	require.NoError(t, err)

	opts.apply = true
	var applied bytes.Buffer
	require.NoError(t, gcRun(ctx, files, opts, now, &applied))
	require.Contains(t, applied.String(), "removed")
	require.True(t, strings.Contains(applied.String(), "search index:") && strings.Contains(applied.String(), "vacuumed"))
	require.False(t, files.Exists(sessionlist.SessionsDir+"/fs_old_archived/flow.jsonl"))
	require.True(t, files.Exists(sessionlist.SessionsDir+"/fs_active/flow.jsonl"))

	_, err = checkpoints.Load(ctx, "old-session")
	require.Error(t, err)
	_, err = checkpoints.Load(ctx, "active-old")
	require.Error(t, err)
	_, err = checkpoints.Load(ctx, "active-waiting")
	require.NoError(t, err)
	_, err = transcripts.Load(ctx, "fs_old_archived:team:call")
	require.Error(t, err)
	_, err = transcripts.Load(ctx, "fs_active:team:call")
	require.NoError(t, err)
	_, err = tasks.Load(ctx, "active-old-task")
	require.Error(t, err)
	_, err = tasks.Load(ctx, "active-running-task")
	require.NoError(t, err)
}

func TestDeleteSessionRemovesDirectoryAndArtifacts(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	files := storage.NewFileStore(".")
	ctx := context.Background()
	for _, id := range []string{"fs_delete", "fs_keep"} {
		require.NoError(t, files.Write(sessionlist.SessionsDir+"/"+id+"/flow.jsonl", []byte("{\"type\":\"session.created\"}\n")))
		require.NoError(t, agent.NewFileTranscriptStore(files).Save(ctx, types.AgentTranscript{ID: id + ":team:call"}))
	}
	require.NoError(t, agent.NewFileCheckpointStore(files).Save(ctx, types.AgentCheckpoint{ID: "cp-del", FlowSessionID: "fs_delete"}))
	require.NoError(t, agent.NewFileToolTaskStore(files).Save(ctx, types.ToolTask{ID: "task-del", FlowSessionID: "fs_delete", Status: types.ToolTaskCompleted}))
	require.DirExists(t, filepath.Join(root, ".agents/data/sessions/fs_delete"))

	require.NoError(t, deleteSession(ctx, files, "fs_delete"))
	require.NoDirExists(t, filepath.Join(root, ".agents/data/sessions/fs_delete"))
	require.DirExists(t, filepath.Join(root, ".agents/data/sessions/fs_keep"))
	_, err := agent.NewFileTranscriptStore(files).Load(ctx, "fs_delete:team:call")
	require.Error(t, err)
	require.NoError(t, os.Remove(filepath.Join(root, ".agents/data/sessions/fs_keep/flow.jsonl")))
}
