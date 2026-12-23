package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

type gcOptions struct {
	apply          bool
	checkpointDays int
	taskDays       int
	searchDays     int
	sessionDays    int
	tmpDays        int
	cacheDays      int
}

// runGCCLI is `heron gc`: a dry-run-by-default cleanup of derived runtime
// data under .agents/data. It never deletes active session logs unless
// --session-days explicitly selects archived sessions older than that.
func runGCCLI(args []string) {
	fs := flag.NewFlagSet("gc", flag.ExitOnError)
	opts := gcOptions{}
	fs.BoolVar(&opts.apply, "apply", false, "delete the reported candidates (default: dry run)")
	fs.IntVar(&opts.checkpointDays, "checkpoint-days", 7, "delete non-waiting checkpoints older than N days (0 disables age pruning)")
	fs.IntVar(&opts.taskDays, "task-days", 7, "delete terminal tool tasks older than N days (0 disables age pruning)")
	fs.IntVar(&opts.searchDays, "search-days", 30, "prune full-text index events for sessions archived more than N days ago (0 disables)")
	fs.IntVar(&opts.sessionDays, "session-days", 0, "delete archived sessions older than N days (0 disables)")
	fs.IntVar(&opts.tmpDays, "tmp-days", 7, "delete session temporary directories older than N days (0 disables)")
	fs.IntVar(&opts.cacheDays, "cache-days", 30, "delete replay scripts and saved tool results older than N days (0 disables)")
	_ = fs.Parse(args)

	if err := gcRun(context.Background(), storage.NewFileStore("."), opts, time.Now().UTC(), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "gc failed:", err)
		os.Exit(1)
	}
}

func gcRun(ctx context.Context, files storage.FileStore, opts gcOptions, now time.Time, out io.Writer) error {
	mode := "dry-run"
	if opts.apply {
		mode = "apply"
	}
	_, _ = fmt.Fprintf(out, "gc (%s)\n", mode)
	root := "."
	if r, ok := files.(interface{ Root() string }); ok && r.Root() != "" {
		root = r.Root()
	}
	obsolete := func(sessionID string) bool { return gcSessionObsolete(files, sessionID) }

	cpStore := agent.NewFileCheckpointStore(files)
	checkpoints, cpErr := cpStore.List(ctx)
	if cpErr != nil {
		return cpErr
	}
	var cpCandidates []types.AgentCheckpoint
	cpCutoff := now.AddDate(0, 0, -opts.checkpointDays)
	for _, cp := range checkpoints {
		waiting := cp.Status == types.TurnWaitingInput || cp.Status == types.TurnWaitingTool || cp.Status == types.TurnWaitingApproval
		if obsolete(cp.FlowSessionID) || (opts.checkpointDays > 0 && !waiting && cp.UpdatedAt.Before(cpCutoff)) {
			cpCandidates = append(cpCandidates, cp)
		}
	}
	var cpBytes int64
	for _, cp := range cpCandidates {
		if path := gcArtifactFile(root, cp.FlowSessionID, "checkpoints", cp.ID); path != "" {
			if info, err := os.Stat(path); err == nil {
				cpBytes += info.Size()
			}
		}
	}
	gcPrint(out, "checkpoints", len(cpCandidates), cpBytes, opts.apply)
	if opts.apply {
		for _, cp := range cpCandidates {
			if err := cpStore.Delete(ctx, cp.ID); err != nil {
				return err
			}
		}
	}

	var trCandidates []string
	var trBytes int64
	nowSessions, err := files.List(sessionlist.SessionsDir)
	if err != nil {
		return err
	}
	for _, sessionID := range nowSessions {
		if err := storage.ValidatePathSegment("session id", sessionID); err != nil || !obsolete(sessionID) {
			continue
		}
		dir := filepath.Join(sessionlist.SessionsDir, sessionID, "transcripts")
		names, listErr := files.List(dir)
		if listErr != nil {
			continue
		}
		for _, name := range names {
			path := filepath.Join(dir, name)
			trCandidates = append(trCandidates, path)
			if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(path))); err == nil {
				trBytes += info.Size()
			}
		}
	}
	gcPrint(out, "transcripts", len(trCandidates), trBytes, opts.apply)
	if opts.apply {
		for _, path := range trCandidates {
			if err := files.Delete(filepath.ToSlash(path)); err != nil {
				return err
			}
		}
	}

	taskStore := agent.NewFileToolTaskStore(files)
	tasks, err := taskStore.List(ctx)
	if err != nil {
		return err
	}
	taskCutoff := now.AddDate(0, 0, -opts.taskDays)
	var taskCandidates []types.ToolTask
	for _, task := range tasks {
		terminal := task.Status == types.ToolTaskCompleted || task.Status == types.ToolTaskFailed || task.Status == types.ToolTaskCancelled
		stale := opts.taskDays > 0 && terminal && !task.UpdatedAt.IsZero() && task.UpdatedAt.Before(taskCutoff)
		if obsolete(task.FlowSessionID) || stale {
			taskCandidates = append(taskCandidates, task)
		}
	}
	var taskBytes int64
	for _, task := range taskCandidates {
		if path := gcArtifactFile(root, task.FlowSessionID, "tool-tasks", task.ID); path != "" {
			if info, err := os.Stat(path); err == nil {
				taskBytes += info.Size()
			}
		}
	}
	gcPrint(out, "tool-tasks", len(taskCandidates), taskBytes, opts.apply)
	if opts.apply {
		for _, task := range taskCandidates {
			if err := taskStore.Delete(ctx, task.ID); err != nil {
				return err
			}
		}
	}

	if opts.searchDays > 0 {
		cutoff := now.AddDate(0, 0, -opts.searchDays)
		report, err := sessionlist.PruneArchivedEvents(files, sessionlist.SessionsDir, cutoff, !opts.apply)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "search index: sessions=%d events=%d", report.Sessions, report.Events)
		if opts.apply && report.Vacuumed {
			_, _ = fmt.Fprint(out, " (vacuumed)")
		}
		_, _ = fmt.Fprintln(out)
	}

	if opts.sessionDays > 0 {
		cutoff := now.AddDate(0, 0, -opts.sessionDays)
		var sessionCandidates []string
		var sessionBytes int64
		names, err := files.List(sessionlist.SessionsDir)
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := storage.ValidatePathSegment("session id", name); err != nil {
				continue
			}
			marker := sessionlist.SessionsDir + "/" + name + "/" + sessionlist.ArchiveMarker
			if !files.Exists(marker) {
				continue
			}
			data, readErr := files.Read(marker)
			if readErr != nil {
				continue
			}
			at, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
			if parseErr != nil || !at.Before(cutoff) {
				continue
			}
			sessionCandidates = append(sessionCandidates, name)
			sessionBytes += gcDirSize(filepath.Join(root, ".agents", "data", "sessions", name))
		}
		gcPrint(out, "archived sessions", len(sessionCandidates), sessionBytes, opts.apply)
		if opts.apply {
			cleaner := agent.SessionCleaner{
				Files:       files,
				Checkpoints: cpStore,
				Transcripts: agent.NewFileTranscriptStore(files),
				Tasks:       taskStore,
			}
			for _, id := range sessionCandidates {
				if err := cleaner.CleanSession(ctx, id); err != nil {
					return err
				}
				if err := storage.RemoveSessionDirectory(files, id); err != nil {
					return err
				}
				if err := sessionlist.DeleteSessionIndex(files, id); err != nil {
					return err
				}
			}
		}
	}

	if opts.tmpDays > 0 {
		cutoff := now.AddDate(0, 0, -opts.tmpDays)
		count, bytes := gcStaleSessionTmpDirs(filepath.Join(root, ".agents", "data", "sessions"), cutoff)
		gcPrint(out, "session tmp dirs", count, bytes, opts.apply)
		if opts.apply {
			if err := storage.PruneSessionTmp(files, time.Duration(opts.tmpDays)*24*time.Hour, now); err != nil {
				return err
			}
		}
	}
	if opts.cacheDays > 0 {
		cutoff := now.AddDate(0, 0, -opts.cacheDays)
		for _, item := range []struct {
			label string
			rel   string
		}{
			{"replay scripts", ".agents/data/scripts"},
			{"tool results", ".agents/data/tool-results"},
		} {
			count, bytes, spots := gcStaleFiles(filepath.Join(root, filepath.FromSlash(item.rel)), cutoff)
			gcPrint(out, item.label, count, bytes, opts.apply)
			if opts.apply {
				for _, path := range spots {
					if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
						return err
					}
				}
			}
		}
	}
	return nil
}

func gcPrint(out io.Writer, label string, count int, bytes int64, apply bool) {
	action := "would remove"
	if apply {
		action = "removed"
	}
	_, _ = fmt.Fprintf(out, "%s: %s %d files (%.1f MB)\n", label, action, count, float64(bytes)/1048576)
}

func gcSessionObsolete(files storage.FileStore, sessionID string) bool {
	if err := storage.ValidatePathSegment("session id", sessionID); err != nil {
		return false
	}
	dir := sessionlist.SessionsDir + "/" + sessionID
	if files.Exists(dir + "/" + sessionlist.ArchiveMarker) {
		return true
	}
	return !files.Exists(dir+"/flow.jsonl") && !files.Exists(dir+"/flow.jsonl"+storage.PackedSuffix)
}

func gcDirSize(path string) int64 {
	var total int64
	_ = filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func gcArtifactFile(root, sessionID, kind, id string) string {
	dir, err := storage.SessionArtifactDir(sessionID, kind)
	if err != nil {
		return ""
	}
	return filepath.Join(root, filepath.FromSlash(dir), id+".json")
}

func gcStaleSessionTmpDirs(sessionsDir string, cutoff time.Time) (int, int64) {
	entries, err := os.ReadDir(sessionsDir)
	if err != nil {
		return 0, 0
	}
	var count int
	var total int64
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(sessionsDir, entry.Name(), "tmp")
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() || !info.ModTime().Before(cutoff) {
			continue
		}
		count++
		total += gcDirSize(dir)
	}
	return count, total
}

func gcStaleFiles(dir string, cutoff time.Time) (int, int64, []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0, nil
	}
	var count int
	var total int64
	var paths []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		count++
		total += info.Size()
		paths = append(paths, filepath.Join(dir, entry.Name()))
	}
	return count, total, paths
}
