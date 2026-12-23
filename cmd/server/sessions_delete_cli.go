package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
)

// runSessionsDeleteCLI implements `heron sessions delete <id> --yes`.
func runSessionsDeleteCLI(args []string) {
	var id string
	confirmed := false
	for _, arg := range args {
		switch arg {
		case "--yes", "-yes":
			confirmed = true
		case "--help", "-h":
			fmt.Println("Usage: heron sessions delete <session-id> --yes")
			return
		default:
			if strings.HasPrefix(arg, "-") {
				continue
			}
			if id == "" {
				id = arg
			}
		}
	}
	if id == "" || !confirmed {
		fmt.Fprintln(os.Stderr, "Usage: heron sessions delete <session-id> --yes")
		os.Exit(1)
	}
	if err := deleteSession(context.Background(), storage.NewFileStore("."), id); err != nil {
		fmt.Fprintln(os.Stderr, "delete session failed:", err)
		os.Exit(1)
	}
	fmt.Printf("deleted session %s\n", id)
}

func deleteSession(ctx context.Context, files storage.FileStore, id string) error {
	if err := storage.ValidatePathSegment("session id", id); err != nil {
		return err
	}
	dir := sessionlist.SessionsDir + "/" + id
	if !files.Exists(dir+"/flow.jsonl") && !files.Exists(dir+"/flow.jsonl"+storage.PackedSuffix) {
		return fmt.Errorf("session %q not found", id)
	}
	cleaner := &agent.SessionCleaner{
		Files:       files,
		Checkpoints: agent.NewFileCheckpointStore(files),
		Transcripts: agent.NewFileTranscriptStore(files),
		Tasks:       agent.NewFileToolTaskStore(files),
	}
	if err := cleaner.CleanSession(ctx, id); err != nil {
		return err
	}
	if err := storage.RemoveSessionDirectory(files, id); err != nil {
		return err
	}
	return sessionlist.DeleteSessionIndex(files, id)
}
