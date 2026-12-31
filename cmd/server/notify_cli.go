package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/internal/transport/im/notify"
	"github.com/heron-ai/heron-engine/internal/transport/im/registry"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const notifyUsageText = `Usage: heron notify send --platform <platform> --to <chat> [--chat-type group|single] [--instance <id>] (--text <text> | --stdin)

Sends one IM message with the credentials from .agents/settings.json im[].
--to must appear in that im[] entry's allow list.

Note: sharing a bot with a running "heron --im <platform>" process competes for
the same long connection (wecom especially); use a different bot or stop --im first.
`

// runNotifyCLI is `heron notify send`: one-shot outbound IM message.
func runNotifyCLI(args []string) {
	if err := runNotify(args, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

type notifyCandidate struct {
	cfg   types.IMConfig
	index int
}

func runNotify(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, notifyUsageText)
		return errors.New("missing subcommand (expected: send)")
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, _ = io.WriteString(stdout, notifyUsageText)
		return nil
	}
	if args[0] != "send" {
		_, _ = io.WriteString(stderr, notifyUsageText)
		return fmt.Errorf("unknown notify subcommand %q", args[0])
	}

	fs := flag.NewFlagSet("notify send", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = io.WriteString(stderr, notifyUsageText) }
	platform := fs.String("platform", "", "IM platform name (feishu | wecom)")
	to := fs.String("to", "", "Target chat/group id (must be in im[].allow)")
	chatType := fs.String("chat-type", "group", "Chat type: group | single")
	instance := fs.String("instance", "", "Instance id (IMConfig.InstanceID()) when the platform has several im entries")
	text := fs.String("text", "", "Message text (mutually exclusive with --stdin)")
	useStdin := fs.Bool("stdin", false, "Read message text from stdin (mutually exclusive with --text)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	plat := strings.TrimSpace(*platform)
	if plat == "" {
		return errors.New("--platform is required")
	}
	target := strings.TrimSpace(*to)
	if target == "" {
		return errors.New("--to is required")
	}
	if *text != "" && *useStdin {
		return errors.New("--text and --stdin are mutually exclusive")
	}
	if *text == "" && !*useStdin {
		return errors.New("one of --text or --stdin is required")
	}
	body := *text
	if *useStdin {
		// 读 stdin 时按两平台里较大的文本上限截断，超限提前报错，不等平台 Send。
		// 150 KiB 是 feishu 的 Limits().MaxTextBytes；wecom 更小（20480）。
		const maxNotifyTextBytes = 150 * 1024
		data, err := io.ReadAll(io.LimitReader(stdin, maxNotifyTextBytes+1))
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		if len(data) > maxNotifyTextBytes {
			return fmt.Errorf("stdin message exceeds limit of %d bytes", maxNotifyTextBytes)
		}
		body = string(data)
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return errors.New("message text is empty")
	}

	cfgs, err := config.NewConfigLoader(".").LoadIMSettings()
	if err != nil {
		return err
	}
	if len(cfgs) == 0 {
		return errors.New("no im section in .agents/settings.json; add an im[] entry with platform, credentials and allow")
	}
	if err := config.ValidateIMSettings(cfgs, registry.Known()); err != nil {
		return err
	}

	var matches []notifyCandidate
	for i, cfg := range cfgs {
		if cfg.Platform == plat {
			matches = append(matches, notifyCandidate{cfg: cfg, index: i})
		}
	}
	if len(matches) == 0 {
		available := make([]string, 0, len(cfgs))
		for _, cfg := range cfgs {
			available = append(available, cfg.Platform)
		}
		return fmt.Errorf("no im entry for platform %q (configured: %s)", plat, strings.Join(available, ", "))
	}
	chosen := matches[0]
	if want := strings.TrimSpace(*instance); want != "" {
		found := false
		for _, m := range matches {
			if m.cfg.InstanceID() == want {
				chosen, found = m, true
				break
			}
		}
		if !found {
			return fmt.Errorf("no %s instance %q (available: %s)", plat, want, strings.Join(candidateIDs(matches), ", "))
		}
	} else if len(matches) > 1 {
		return fmt.Errorf("multiple %s im entries; pass --instance (%s)", plat, strings.Join(candidateIDs(matches), ", "))
	}

	ref, err := notify.SendAt(context.Background(), chosen.cfg, chosen.index, target, strings.TrimSpace(*chatType), body)
	if err != nil {
		return err
	}
	line := fmt.Sprintf("instance=%s chat=%s", ref.Instance, ref.ChatID)
	if ref.MessageID != "" {
		line += " message_id=" + ref.MessageID
	}
	_, _ = fmt.Fprintln(stdout, line)
	return nil
}

func candidateIDs(matches []notifyCandidate) []string {
	ids := make([]string, 0, len(matches))
	for _, m := range matches {
		ids = append(ids, m.cfg.InstanceID())
	}
	return ids
}
