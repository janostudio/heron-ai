package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
)

func runSessionsCLI(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: heron sessions search <query> [--session <id>] [--limit N] | heron sessions reindex | heron sessions delete <id> --yes")
		os.Exit(1)
	}
	switch args[0] {
	case "search":
		runSessionsSearchCLI(args[1:])
	case "reindex":
		runSessionsReindexCLI(args[1:])
	case "delete":
		runSessionsDeleteCLI(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "Unknown sessions subcommand %q\n", args[0])
		os.Exit(1)
	}
}

func runSessionsSearchCLI(args []string) {
	sessionID := ""
	limit := 20
	var queryParts []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--session", "-session":
			if i+1 < len(args) {
				i++
				sessionID = args[i]
			}
		case "--limit", "-limit":
			if i+1 < len(args) {
				i++
				_, _ = fmt.Sscanf(args[i], "%d", &limit)
			}
		default:
			queryParts = append(queryParts, args[i])
		}
	}
	query := strings.TrimSpace(strings.Join(queryParts, " "))
	if query == "" {
		fmt.Fprintln(os.Stderr, "Usage: heron sessions search <query> [--session <id>] [--limit N]")
		os.Exit(1)
	}
	store := storage.NewFileStore(".")
	result, err := sessionlist.SearchEvents(store, sessionlist.SessionsDir, query, sessionID, limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	for _, hit := range result.Hits {
		fmt.Printf("%s\t%s\t%d\t%s\t%s\t%s\n", hit.SessionID, hit.Layer, hit.Seq, hit.Type, hit.CreatedAt.Format(time.RFC3339), hit.Snippet)
	}
	fmt.Printf("%d hit(s)\n", len(result.Hits))
}

func runSessionsReindexCLI(args []string) {
	_ = args
	store := storage.NewFileStore(".")
	stats, err := sessionlist.ReindexSessions(store, sessionlist.SessionsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Reindexed sessions: %d session(s), %d event(s), %d term(s)\n", stats.Sessions, stats.Events, stats.Terms)
}

// runList implements `heron --list`.
//
// Behaviour splits on whether the terminal is interactive:
//   - stdout AND stdin are a tty: show a full-screen picker and, on selection,
//     resume that session in the TUI.
//   - otherwise (a pipe, redirect, or CI): print a plain-text list so
//     `heron --list | grep …` works and never blocks on a full-screen UI.
