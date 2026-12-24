package agent

import (
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ReplayedCompaction is one compaction boundary found in the event log.
type ReplayedCompaction struct {
	Seq          int64
	Summary      string
	DroppedCount int
}

// ReplayedConversation is one agent's conversation rebuilt from the session
// event log.
//
// Two views come out of the same fold, and the difference between them is why
// the log is kept at all:
//
//   - Full is every message the agent ever exchanged. Nothing is dropped, so a
//     question about what happened earlier still has an answer after the model
//     has been compacted several times.
//   - Messages is what the model's context held after the last compaction
//     boundary: the summary, then the messages that survived it.
//
// ReplayConversation is the read side only. It does not touch the transcript
// cache, the context manager, or the event log.
type ReplayedConversation struct {
	Messages    []types.Message
	Full        []types.Message
	Compactions []ReplayedCompaction
}

// ReplayConversation folds the session event log into the conversation one
// agent ran. callTurnID identifies the agent instance (every agent event
// carries it); an empty value replays every agent in the session.
//
// The fold is deterministic: the same events always produce the same messages
// in the same order, which is what makes the log usable as the record rather
// than a debugging aid.
func ReplayConversation(events []storage.SessionEvent, callTurnID string) ReplayedConversation {
	recalled := RecalledTurnIDs(events)
	ordered := make([]storage.SessionEvent, 0, len(events))
	for _, event := range events {
		if callTurnID != "" && event.CallTurnID != callTurnID {
			continue
		}
		// A recalled turn is no longer part of the conversation. Only the
		// message-bearing events are skipped: the compaction boundary stays,
		// because dropping it would put back the messages it already folded away.
		if recalled[event.FlowTurnID] && conversationEvent(event.Type) {
			continue
		}
		ordered = append(ordered, event)
	}
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Seq < ordered[j].Seq })

	result := ReplayedConversation{
		Messages: make([]types.Message, 0, len(ordered)),
		Full:     make([]types.Message, 0, len(ordered)),
	}
	// Image messages for a tool batch belong after every tool result of that
	// batch, matching the live conversation; interleaving them breaks the
	// tool_calls pairing strict providers enforce.
	var pendingImages []types.Message
	flushImages := func() {
		for _, message := range pendingImages {
			result.append(message)
		}
		pendingImages = nil
	}
	for _, event := range ordered {
		switch event.Type {
		case types.EventAgentTurnStarted:
			flushImages()
			input := strings.TrimSpace(payloadString(event.Payload, "input"))
			if input == "" {
				// A wake-up turn carries no user message of its own.
				continue
			}
			result.append(types.Message{Role: "user", Content: input})

		case types.EventAgentModelResponse:
			flushImages()
			message := modelResponseMessage(event.Payload)
			if strings.TrimSpace(message.Content) == "" && len(message.ToolCalls) == 0 {
				continue
			}
			result.append(message)

		case types.EventToolCallCompleted, types.EventToolCallFailed:
			result.append(toolResultMessage(event.Payload))
			if imageMessage, ok := toolResultImageMessage(event.Payload); ok {
				pendingImages = append(pendingImages, imageMessage)
			}

		case types.EventContextCompacted:
			flushImages()
			result.applyCompaction(ReplayedCompaction{
				Seq:          event.Seq,
				Summary:      payloadString(event.Payload, "summary"),
				DroppedCount: payloadInt(event.Payload, "dropped_count"),
			})
		}
	}
	flushImages()
	return result
}

// append records a message in both views.
func (c *ReplayedConversation) append(message types.Message) {
	c.Full = append(c.Full, message)
	c.Messages = append(c.Messages, message)
}

// applyCompaction rewrites the live view the way the manager did: the summary
// replaces everything before it and the last groups survive after it. The full
// view is untouched — that is the history the log exists to keep.
//
// dropped_count counts message groups, not messages, so the split uses the same
// grouping the manager used (an assistant message with tool calls absorbs the
// tool results that answer it).
func (c *ReplayedConversation) applyCompaction(boundary ReplayedCompaction) {
	c.Compactions = append(c.Compactions, boundary)

	messages := c.Messages
	if boundary.DroppedCount > 0 {
		groups := splitMessageGroups(messages)
		dropped := boundary.DroppedCount
		if dropped >= len(groups) {
			dropped = len(groups)
		}
		messages = nil
		for _, group := range groups[dropped:] {
			messages = append(messages, group...)
		}
	}

	next := make([]types.Message, 0, len(messages)+1)
	if strings.TrimSpace(boundary.Summary) != "" {
		next = append(next, types.Message{
			Role:    "user",
			Content: appendCompactionSummary("", boundary.Summary),
		})
	}
	next = append(next, messages...)
	c.Messages = next
}

// RecalledTurnIDs is every turn this session has recalled.
//
// Every reader derives its answer from this one function: the replay below, the
// viewer's filter, the session list. Parsing the payload in several places is
// how two views end up disagreeing about which turns still exist.
func RecalledTurnIDs(events []storage.SessionEvent) map[string]bool {
	out := make(map[string]bool)
	for _, event := range events {
		if event.Type != types.EventTurnRecalled {
			continue
		}
		if event.FlowTurnID != "" {
			out[event.FlowTurnID] = true
		}
		for _, id := range payloadStringSlice(event.Payload, "flow_turn_ids") {
			if id != "" {
				out[id] = true
			}
		}
	}
	return out
}

// conversationEvent reports whether an event type produces a message. A recall
// skips exactly these; anything else (compaction boundaries above all) has to
// keep folding the way it did.
func conversationEvent(eventType string) bool {
	switch eventType {
	case types.EventAgentTurnStarted, types.EventAgentModelResponse,
		types.EventToolCallCompleted, types.EventToolCallFailed:
		return true
	}
	return false
}

// replayedMessage is one message plus whether it belongs to a recalled turn.
type replayedMessage struct {
	message  types.Message
	recalled bool
}

// CompactionCoversRecall reports whether any recalled turn was already folded
// into a compaction summary.
//
// The test is the same fold the manager performed: splitMessageGroups defines
// what a boundary drops, and a recalled message inside the dropped prefix means
// the summary already carries it. Recalling such a turn would delete the
// messages while leaving the model with the summary — the user would be told
// the turn is gone and the model would still know about it.
func CompactionCoversRecall(events []storage.SessionEvent, callTurnIDs []string, recalled map[string]bool) bool {
	if len(recalled) == 0 {
		return false
	}
	agents := callTurnIDs
	if len(agents) == 0 {
		seen := make(map[string]bool)
		for _, event := range events {
			if event.CallTurnID != "" && !seen[event.CallTurnID] {
				seen[event.CallTurnID] = true
				agents = append(agents, event.CallTurnID)
			}
		}
	}
	if len(agents) == 0 {
		// One fold over everything: the caller has no per-agent breakdown, and an
		// empty filter is the whole session's conversation.
		agents = append(agents, "")
	}
	for _, callTurnID := range agents {
		if compactionCoversAgent(events, callTurnID, recalled) {
			return true
		}
	}
	return false
}

func compactionCoversAgent(events []storage.SessionEvent, callTurnID string, recalled map[string]bool) bool {
	ordered := make([]storage.SessionEvent, 0, len(events))
	for _, event := range events {
		if callTurnID != "" && event.CallTurnID != callTurnID {
			continue
		}
		ordered = append(ordered, event)
	}
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Seq < ordered[j].Seq })

	live := make([]replayedMessage, 0, len(ordered))
	for _, event := range ordered {
		tainted := recalled[event.FlowTurnID]
		switch event.Type {
		case types.EventAgentTurnStarted:
			input := strings.TrimSpace(payloadString(event.Payload, "input"))
			if input == "" {
				continue
			}
			live = append(live, replayedMessage{message: types.Message{Role: "user", Content: input}, recalled: tainted})
		case types.EventAgentModelResponse:
			message := modelResponseMessage(event.Payload)
			if strings.TrimSpace(message.Content) == "" && len(message.ToolCalls) == 0 {
				continue
			}
			live = append(live, replayedMessage{message: message, recalled: tainted})
		case types.EventToolCallCompleted, types.EventToolCallFailed:
			live = append(live, replayedMessage{message: toolResultMessage(event.Payload), recalled: tainted})
		case types.EventContextCompacted:
			dropped := payloadInt(event.Payload, "dropped_count")
			if dropped > 0 {
				groups := splitReplayedGroups(live)
				if dropped >= len(groups) {
					dropped = len(groups)
				}
				for _, group := range groups[:dropped] {
					for _, item := range group {
						if item.recalled {
							return true
						}
					}
				}
				live = nil
				for _, group := range groups[dropped:] {
					live = append(live, group...)
				}
			}
			if summary := strings.TrimSpace(payloadString(event.Payload, "summary")); summary != "" {
				summaryMessage := replayedMessage{message: types.Message{
					Role:    "user",
					Content: appendCompactionSummary("", summary),
				}}
				live = append([]replayedMessage{summaryMessage}, live...)
			}
		}
	}
	return false
}

// splitReplayedGroups applies splitMessageGroups' rule to the tagged slice: an
// assistant message with tool calls absorbs the tool results that answer it.
func splitReplayedGroups(items []replayedMessage) [][]replayedMessage {
	var groups [][]replayedMessage
	for i := 0; i < len(items); {
		group := []replayedMessage{items[i]}
		if items[i].message.Role == "assistant" && len(items[i].message.ToolCalls) > 0 {
			for i+1 < len(items) && items[i+1].message.Role == "tool" {
				group = append(group, items[i+1])
				i++
			}
		}
		groups = append(groups, group)
		i++
	}
	return groups
}
