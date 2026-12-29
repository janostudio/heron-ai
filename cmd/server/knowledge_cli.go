package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/internal/storage"
)

func runLearnCLI(args []string) {
	fs := flag.NewFlagSet("learn", flag.ExitOnError)
	flow := fs.String("flow", "", "Flow config path (default: .agents/flows/default.yml)")
	modelOverride := fs.String("model", "", "Override the default model (models.json \"model\" field)")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Usage: heron knowledge <session-id> [--flow <path>] [--model <name>]")
		os.Exit(1)
	}
	sessionID := fs.Arg(0)

	flowPath := resolveFlowPath(*flow)
	if flowPath == "" {
		fmt.Fprintln(os.Stderr, "Error: a new-format Flow config is required")
		fmt.Fprintln(os.Stderr, "Use --flow .agents/flows/default.yml")
		os.Exit(1)
	}

	if err := learnSessions(flowPath, *modelOverride, sessionID); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

// learnAllSessions enumerates every session directory and incrementally learns
// each one (skipping sessions with no new events since their last checkpoint).
func learnAllSessions(flowPath, modelOverride string) error {
	return learnSessions(flowPath, modelOverride, "")
}

// learnSessions builds the model provider and runs one digest pass through the
// same service the Knowledge tool and the HTTP endpoints use.
func learnSessions(flowPath, modelOverride, sessionID string) error {
	ctx := context.Background()
	definitions, provider, err := buildProvider(ctx, flowPath, modelOverride)
	if err != nil {
		return err
	}
	service := knowledge.NewDigestService(knowledge.DigestOptions{
		Files:            storage.NewFileStore("."),
		Provider:         provider,
		SummaryModel:     func() string { return definitions.Knowledge.SummaryModel },
		SystemPrompt:     func() string { return definitions.Knowledge.Prompt },
		SystemPromptFile: func() string { return definitions.Knowledge.PromptFile },
	})
	result, err := service.Learn(ctx, knowledge.LearnRequest{SessionID: sessionID})
	if err != nil {
		return err
	}
	printLearnResult(result)
	for _, session := range result.Sessions {
		if session.Error != "" {
			return fmt.Errorf("learn session %q: %s", session.SessionID, session.Error)
		}
	}
	return nil
}

// printLearnResult renders one digest pass for a terminal reader.
func printLearnResult(result knowledge.LearnResult) {
	for _, session := range result.Sessions {
		switch session.Status {
		case knowledge.LearnStatusLearned:
			for _, entry := range session.Entries {
				fmt.Printf("Knowledge learned: %s [%s/%s/%s]\n", entry.ID, entry.Kind, entry.Topic, entry.Scope)
			}
			for _, id := range session.Updated {
				fmt.Printf("Knowledge updated: %s\n", id)
			}
		case knowledge.LearnStatusNoNewEvents:
			fmt.Printf("Session %q: no new events, skipped.\n", session.SessionID)
		case knowledge.LearnStatusNoDistillableEvents:
			fmt.Printf("Session %q: no distillable events, checkpoint advanced.\n", session.SessionID)
		case knowledge.LearnStatusNoNewKnowledge:
			fmt.Printf("Session %q: no new knowledge produced.\n", session.SessionID)
		}
		for _, warning := range session.Warnings {
			fmt.Fprintf(os.Stderr, "Warning: %s\n", warning)
		}
		if session.Error != "" {
			fmt.Fprintf(os.Stderr, "Error: %s\n", session.Error)
		}
	}
	fmt.Printf("Learned %d session(s).\n", result.Learned)
	if result.BudgetReached {
		fmt.Printf("Budget reached; remaining: %d\n", len(result.RemainingSessions))
	}
}

// runKnowledgeCLI dispatches `heron knowledge <sid|gc>`. With no argument it
// learns every session; with `gc` it archives stale knowledge; otherwise the
// argument is treated as a session id to learn incrementally.
func runKnowledgeCLI(args []string) {
	if len(args) == 0 {
		flowPath := resolveFlowPath("")
		if flowPath == "" {
			fmt.Fprintln(os.Stderr, "Error: a new-format Flow config is required")
			fmt.Fprintln(os.Stderr, "Use --flow .agents/flows/default.yml")
			os.Exit(1)
		}
		if err := learnAllSessions(flowPath, ""); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	switch args[0] {
	case "gc":
		runKnowledgeGCCLI(args[1:])
	case "list":
		runKnowledgeListCLI(args[1:])
	case "read":
		runKnowledgeReadCLI(args[1:])
	case "links":
		runKnowledgeLinksCLI(args[1:])
	case "graph":
		runKnowledgeGraphCLI(args[1:])
	case "tags":
		runKnowledgeTagsCLI(args[1:])
	case "reindex":
		runKnowledgeReindexCLI(args[1:])
	case "curate":
		runKnowledgeCurateCLI(args[1:])
	default:
		runLearnCLI(args)
	}
}

// runKnowledgeListCLI prints knowledge entry metadata from the visible trees.
func runKnowledgeListCLI(args []string) {
	fs := flag.NewFlagSet("knowledge list", flag.ExitOnError)
	scope := fs.String("scope", "", "Filter by scope: flow|team|agent")
	kind := fs.String("kind", "", "Filter by kind: fact|rule|preference|procedure|decision|lesson")
	topic := fs.String("topic", "", "Filter by topic slug")
	tag := fs.String("tag", "", "Filter by tag slug")
	status := fs.String("status", "active", "Filter by status: active|archived|all")
	query := fs.String("query", "", "Words matched against id, title, summary and keys")
	limit := fs.Int("limit", 50, "Maximum entries returned")
	_ = fs.Parse(args)

	service := knowledge.NewDigestService(knowledge.DigestOptions{Files: storage.NewFileStore(".")})
	result, err := service.List(context.Background(), knowledge.ListRequest{
		Scope:  *scope,
		Kind:   *kind,
		Topic:  *topic,
		Tag:    *tag,
		Query:  *query,
		Status: *status,
		Limit:  *limit,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	for _, entry := range result.Entries {
		fmt.Printf("%s\t%s\t%s\t%v\t%s\t%s\t%s\t%s\n", entry.ID, entry.Kind, entry.Topic, entry.Tags, entry.Scope, entry.Confidence, entry.Title, entry.Path)
	}
	fmt.Printf("%d entr%s shown (of %d)\n", len(result.Entries), map[bool]string{true: "ies", false: "y"}[len(result.Entries) == 1], result.Total)
}

// runKnowledgeReadCLI prints one page with transclusions expanded plus links.
func runKnowledgeReadCLI(args []string) {
	fs := flag.NewFlagSet("knowledge read", flag.ExitOnError)
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Usage: heron knowledge read <id|topic/id>")
		os.Exit(1)
	}
	service := knowledge.NewDigestService(knowledge.DigestOptions{Files: storage.NewFileStore(".")})
	result, err := service.ReadPage(context.Background(), fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("# %s (%s)\n", result.Entry.Title, result.Entry.ID)
	fmt.Printf("topic=%s tags=%v scope=%s path=%s\n\n", result.Entry.Topic, result.Entry.Tags, result.Entry.Scope, result.Entry.Path)
	fmt.Println(result.Body)
	printPageLinks(result.Links, result.Backlinks)
}

// runKnowledgeLinksCLI prints one page's outbound links and backlinks.
func runKnowledgeLinksCLI(args []string) {
	fs := flag.NewFlagSet("knowledge links", flag.ExitOnError)
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "Usage: heron knowledge links <id|topic/id>")
		os.Exit(1)
	}
	service := knowledge.NewDigestService(knowledge.DigestOptions{Files: storage.NewFileStore(".")})
	result, err := service.Links(context.Background(), fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("%s (%s)\n", result.ID, result.Path)
	printPageLinks(result.Links, result.Backlinks)
}

func printPageLinks(links []knowledge.PageLink, backlinks []knowledge.Backlink) {
	if len(links) > 0 {
		fmt.Println("\nlinks:")
		for _, link := range links {
			resolved := "(unresolved)"
			if link.Resolved {
				resolved = link.Path
			}
			fmt.Printf("- %s -> %s %s\n", link.Relation, link.Target, resolved)
		}
	}
	if len(backlinks) > 0 {
		fmt.Println("\nbacklinks:")
		for _, backlink := range backlinks {
			fmt.Printf("- %s <- %s (%s) [%s]\n", backlink.Relation, backlink.SourceID, backlink.SourceTitle, backlink.SourcePath)
		}
	}
}

// runKnowledgeGraphCLI prints the filtered link graph.
func runKnowledgeGraphCLI(args []string) {
	fs := flag.NewFlagSet("knowledge graph", flag.ExitOnError)
	scope := fs.String("scope", "", "Filter by scope: flow|team|agent")
	kind := fs.String("kind", "", "Filter by kind")
	topic := fs.String("topic", "", "Filter by topic slug")
	tag := fs.String("tag", "", "Filter by tag slug")
	limit := fs.Int("limit", 200, "Maximum nodes")
	_ = fs.Parse(args)
	service := knowledge.NewDigestService(knowledge.DigestOptions{Files: storage.NewFileStore(".")})
	result, err := service.Graph(context.Background(), knowledge.GraphRequest{
		Scope: *scope, Kind: *kind, Topic: *topic, Tag: *tag, Limit: *limit,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	for _, node := range result.Nodes {
		fmt.Printf("node\t%s\t%s\t%s\t%s\n", node.ID, node.Topic, node.Kind, node.Title)
	}
	for _, edge := range result.Edges {
		fmt.Printf("edge\t%s\t%s\t%s\n", edge.From, edge.Relation, edge.To)
	}
	fmt.Printf("%d node(s), %d edge(s) (total %d)\n", len(result.Nodes), len(result.Edges), result.Total)
}

// runKnowledgeTagsCLI prints tag counts.
func runKnowledgeTagsCLI(args []string) {
	fs := flag.NewFlagSet("knowledge tags", flag.ExitOnError)
	_ = fs.Parse(args)
	service := knowledge.NewDigestService(knowledge.DigestOptions{Files: storage.NewFileStore(".")})
	result, err := service.Tags(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	for _, tag := range result.Tags {
		fmt.Printf("%s\t%d\n", tag.Tag, tag.Count)
	}
}

// runKnowledgeReindexCLI rebuilds the derived knowledge index from files.
func runKnowledgeReindexCLI(args []string) {
	fs := flag.NewFlagSet("knowledge reindex", flag.ExitOnError)
	_ = fs.Parse(args)
	service := knowledge.NewDigestService(knowledge.DigestOptions{Files: storage.NewFileStore(".")})
	stats, err := service.Reindex(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Reindexed: %d page(s) (%d active), %d term(s), %d link(s), %d tag(s) (%d active)\n",
		stats.Pages, stats.ActivePages, stats.Terms, stats.Links, stats.Tags, stats.ActiveTags)
}

// runKnowledgeCurateCLI asks the summary model for cleanup operations; with
// --apply the validated archive/merge operations are written.
func runKnowledgeCurateCLI(args []string) {
	fs := flag.NewFlagSet("knowledge curate", flag.ExitOnError)
	flow := fs.String("flow", "", "Flow config path (default: .agents/flows/default.yml)")
	scope := fs.String("scope", "", "Limit curation to one scope: flow|team|agent")
	kind := fs.String("kind", "", "Limit curation to one kind")
	topic := fs.String("topic", "", "Limit curation to one topic slug")
	tag := fs.String("tag", "", "Limit curation to one tag slug")
	modelOverride := fs.String("model", "", "Override the default model (models.json \"model\" field)")
	apply := fs.Bool("apply", false, "Write the validated archive/merge operations")
	_ = fs.Parse(args)

	flowPath := resolveFlowPath(*flow)
	if flowPath == "" {
		fmt.Fprintln(os.Stderr, "Error: a new-format Flow config is required")
		fmt.Fprintln(os.Stderr, "Use --flow .agents/flows/default.yml")
		os.Exit(1)
	}
	ctx := context.Background()
	definitions, provider, err := buildProvider(ctx, flowPath, *modelOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	service := knowledge.NewDigestService(knowledge.DigestOptions{
		Files:        storage.NewFileStore("."),
		Provider:     provider,
		SummaryModel: func() string { return definitions.Knowledge.SummaryModel },
	})
	result, err := service.Curate(ctx, knowledge.CurateRequest{
		Scope: *scope,
		Kind:  *kind,
		Topic: *topic,
		Tag:   *tag,
		Apply: *apply,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	printCurateResult(result)
}

func printCurateResult(result knowledge.CurateResult) {
	if result.DryRun {
		fmt.Printf("Dry run: %d entries considered, %d operation(s) proposed\n", result.Considered, len(result.Operations))
	} else {
		fmt.Printf("Curated: %d entries considered, %d operation(s), %d applied\n", result.Considered, len(result.Operations), len(result.Applied))
	}
	for _, op := range result.Operations {
		switch op.Op {
		case "archive":
			fmt.Printf("- archive %s: %s\n", op.ID, op.Reason)
		case "merge":
			fmt.Printf("- merge keep=%s drop=%s: %s\n", op.KeepID, strings.Join(op.DropIDs, ","), op.Reason)
		}
	}
	for _, applied := range result.Applied {
		fmt.Printf("applied: %s\n", applied)
	}
	for _, warning := range result.Errors {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", warning)
	}
}

// runKnowledgeGCCLI archives stale knowledge.
//
// Only an explicit expires_at is consulted: age by itself archives nothing,
// and an entry with no expires_at is kept indefinitely.
func runKnowledgeGCCLI(args []string) {
	fs := flag.NewFlagSet("knowledge gc", flag.ExitOnError)
	_ = fs.Parse(args)

	service := knowledge.NewDigestService(knowledge.DigestOptions{
		Files: storage.NewFileStore("."),
	})
	result, err := service.GC(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	for _, id := range result.Archived {
		fmt.Printf("Archived %q\n", id)
	}
	fmt.Printf("GC complete: %d knowledge archived.\n", result.Count)
}
