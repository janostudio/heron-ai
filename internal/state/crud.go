package state

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// StateField identifies one field of an Agent instance's state. A field is
// backed by exactly one block file.
type StateField string

const (
	FieldGoal          StateField = types.StateBlockGoal
	FieldConfirmed     StateField = types.StateBlockConfirmed
	FieldOpenQuestions StateField = types.StateBlockOpenQuestions
	FieldDecisions     StateField = types.StateBlockDecisions
	FieldNextSteps     StateField = types.StateBlockNextSteps
	FieldWorkspace     StateField = types.StateBlockWorkspace
	FieldRecordIDs     StateField = types.StateBlockRecordIDs
)

// itemSeq is the fallback for newItemID when the random source fails.
var itemSeq atomic.Uint64

// newItemID returns an id that stays unique across process restarts, so two
// entries written by different engine runs never share an address.
func newItemID() string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("i-%d", itemSeq.Add(1))
	}
	return "i-" + hex.EncodeToString(buf[:])
}

const (
	maxGoalTextChars      = 1000
	maxNextStepTextChars  = 300
	maxStateItemTextChars = 500
)

func itemTextLimit(field StateField) int {
	switch field {
	case FieldGoal:
		return maxGoalTextChars
	case FieldNextSteps:
		return maxNextStepTextChars
	default:
		return maxStateItemTextChars
	}
}

func validateEntryText(field StateField, text string) error {
	limit := itemTextLimit(field)
	if count := utf8.RuneCountInString(text); count > limit {
		return fmt.Errorf("state: %s entry is %d chars, limit is %d; keep entries short and put long content in a record or file", field, count, limit)
	}
	return nil
}

// NextItemID returns a fresh, unique StateItem id for callers that construct
// StateItems outside the CRUD methods (e.g. the runtime's automatic state
// updates).
func (s *Store) NextItemID() string {
	return newItemID()
}

// withBlockLock runs fn while holding the write lock of one Agent's block.
// Block granularity is what makes the directory layout pay off: two instances
// editing different blocks do not contend. It never blocks — a busy block
// returns an error.
func (s *Store) withBlockLock(agentID, block string, fn func() error) error {
	unlock, acquired := s.locks.TryLock(s.lockKey(agentID, block))
	if !acquired {
		return fmt.Errorf("state: agent %q block %q is busy: another write is in flight, retry after it finishes", agentID, block)
	}
	defer unlock()
	return fn()
}

func (s *Store) lockKey(agentID, block string) string {
	return "instance:" + s.flowSessionID + "/" + s.instanceSegment + "/" + agentID + "/" + block
}

// AddResult reports what one append produced: the new entry id, entries
// evicted to stay within max_items, and the block size after the write.
type AddResult struct {
	ID      string
	Evicted []string
	Entries int
}

// Add appends an entry to the given field, generating a fresh id. agentID
// scopes the whiteboard; actor is the "agent(instance)" attribution recorded
// as AddedBy (it may be empty for non-instance callers).
//
// status is only meaningful for next_steps, the todo list. Empty reads as
// pending; at most one entry may be in_progress, matching the rule that one
// task is being worked on at a time.
func (s *Store) Add(ctx context.Context, agentID string, field StateField, text string, status string, actor string) error {
	_, err := s.AddEntry(ctx, agentID, field, text, status, actor)
	return err
}

// AddEntry is Add with the resulting details the State tool reports back.
func (s *Store) AddEntry(ctx context.Context, agentID string, field StateField, text string, status string, actor string) (AddResult, error) {
	if err := contextErr(ctx); err != nil {
		return AddResult{}, err
	}
	switch field {
	case FieldWorkspace:
		return AddResult{}, errors.New("state: workspace entries are structural; add them via AppendWorkspace")
	case FieldRecordIDs:
		if err := s.AppendRecordIDs(ctx, agentID, text); err != nil {
			return AddResult{}, err
		}
		return AddResult{}, nil
	case FieldGoal:
		return AddResult{}, errors.New("state: goal is single-valued; use SetGoal")
	case FieldConfirmed, FieldOpenQuestions, FieldDecisions, FieldNextSteps:
	default:
		return AddResult{}, fmt.Errorf("state: unsupported field %q", field)
	}
	if err := validateEntryText(field, text); err != nil {
		return AddResult{}, err
	}

	normalized, err := normalizeStatus(status)
	if err != nil {
		return AddResult{}, err
	}
	if field != FieldNextSteps {
		// Only the todo list carries a lifecycle; a "completed" decision is
		// meaningless and would invite the model to manage a state that has no
		// meaning.
		normalized = ""
	}
	result := AddResult{}
	err = s.withBlockLock(agentID, string(field), func() error {
		block, err := s.LoadBlock(ctx, agentID, string(field))
		if err != nil {
			return err
		}
		// The check reads the very block this write replaces, under the same
		// lock. Outside it two writers could both pass the check, and the
		// later one would only discover the contention as a busy error.
		if normalized == types.StateStatusInProgress {
			if err := singleInProgressIn(block, field, ""); err != nil {
				return err
			}
		}
		if s.limits.MaxItems > 0 && len(block.Items) >= s.limits.MaxItems {
			evictedIndex := -1
			for i, item := range block.Items {
				if item.Status == types.StateStatusCompleted {
					evictedIndex = i
					break
				}
			}
			if evictedIndex < 0 {
				return fmt.Errorf("state block %s is full (max_items=%d); remove stale entries first", field, s.limits.MaxItems)
			}
			result.Evicted = append(result.Evicted, block.Items[evictedIndex].ID)
			block.Items = append(block.Items[:evictedIndex], block.Items[evictedIndex+1:]...)
		}
		id := newItemID()
		block.Items = append(block.Items, types.StateItem{
			ID: id, Text: text, Status: normalized, AddedBy: actor,
		})
		if err := s.SaveBlock(ctx, agentID, block); err != nil {
			return err
		}
		result.ID = id
		result.Entries = len(block.Items)
		return nil
	})
	if err != nil {
		return AddResult{}, err
	}
	return result, nil
}

// singleInProgressIn rejects a second in_progress entry in one loaded block.
// Silently demoting the older one would lose the fact that two things were
// started. It takes the block the caller is about to write, so the check and
// the write it guards happen under one lock.
func singleInProgressIn(block types.StateBlock, field StateField, exceptID string) error {
	items, ok := listItems(&block)
	if !ok {
		return fmt.Errorf("state: field %q has no entry list", field)
	}
	for _, item := range *items {
		if item.ID == exceptID {
			continue
		}
		if item.Status == types.StateStatusInProgress {
			return fmt.Errorf("state: %s already has an in_progress entry (%s); finish it or mark it completed first", field, item.ID)
		}
	}
	return nil
}

// Remove deletes one entry. For item lists id is the StateItem.ID; for
// workspace it is the Path; for record_ids it is the value.
func (s *Store) Remove(ctx context.Context, agentID string, field StateField, id string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	blockName := string(field)
	if !validBlock(blockName) {
		return fmt.Errorf("state: unsupported field %q", field)
	}
	return s.withBlockLock(agentID, blockName, func() error {
		block, err := s.LoadBlock(ctx, agentID, blockName)
		if err != nil {
			return err
		}
		switch field {
		case FieldWorkspace:
			next := block.Workspace[:0]
			removed := false
			for _, item := range block.Workspace {
				if item.Path == id {
					removed = true
					continue
				}
				next = append(next, item)
			}
			if !removed {
				return fmt.Errorf("state: workspace entry %q not found", id)
			}
			block.Workspace = next
		case FieldRecordIDs:
			next := block.RecordIDs[:0]
			removed := false
			for _, value := range block.RecordIDs {
				if value == id {
					removed = true
					continue
				}
				next = append(next, value)
			}
			if !removed {
				return fmt.Errorf("state: record id %q not found", id)
			}
			block.RecordIDs = next
		default:
			matches := 0
			for _, item := range block.Items {
				if item.ID == id {
					matches++
				}
			}
			if matches == 0 {
				return fmt.Errorf("state: item %q not found in %s", id, field)
			}
			if matches > 1 {
				return fmt.Errorf("state: id %q is ambiguous in %s (%d entries); list the block again", id, field, matches)
			}
			next := block.Items[:0]
			for _, item := range block.Items {
				if item.ID == id {
					continue
				}
				next = append(next, item)
			}
			block.Items = next
		}
		return s.SaveBlock(ctx, agentID, block)
	})
}

// Update rewrites one entry identified by id and records actor as HandledBy.
// Empty text keeps the current text; empty status keeps the current status, so
// "mark it in_progress" and "rewrite it" are the same call.
func (s *Store) Update(ctx context.Context, agentID string, field StateField, id, text, status, actor string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	blockName := string(field)
	if !validBlock(blockName) {
		return fmt.Errorf("state: unsupported field %q", field)
	}
	if field != FieldNextSteps && strings.TrimSpace(status) != "" {
		return fmt.Errorf("state: status only applies to %s", FieldNextSteps)
	}
	if field == FieldGoal {
		if strings.TrimSpace(text) == "" {
			return errors.New("state: goal update requires text; use clear to empty it")
		}
		return s.SetGoal(ctx, agentID, text)
	}
	if strings.TrimSpace(text) != "" {
		if err := validateEntryText(field, text); err != nil {
			return err
		}
	}
	normalized, err := normalizeStatus(status)
	if err != nil {
		return err
	}
	return s.withBlockLock(agentID, blockName, func() error {
		block, err := s.LoadBlock(ctx, agentID, blockName)
		if err != nil {
			return err
		}
		items, ok := listItems(&block)
		if !ok {
			return fmt.Errorf("state: field %q is not updatable", field)
		}
		matches := 0
		target := -1
		for i := range *items {
			if (*items)[i].ID == id {
				matches++
				if target < 0 {
					target = i
				}
			}
		}
		if matches == 0 {
			return fmt.Errorf("state: item %q not found in %s", id, field)
		}
		if matches > 1 {
			return fmt.Errorf("state: id %q is ambiguous in %s (%d entries); list the block again", id, field, matches)
		}
		if normalized == types.StateStatusInProgress {
			if err := singleInProgressIn(block, field, id); err != nil {
				return err
			}
		}
		if strings.TrimSpace(text) != "" {
			(*items)[target].Text = text
		}
		if field == FieldNextSteps {
			if strings.TrimSpace(status) != "" {
				(*items)[target].Status = normalized
			} else if (*items)[target].Status == "" {
				(*items)[target].Status = types.StateStatusPending
			}
		}
		(*items)[target].HandledBy = actor
		return s.SaveBlock(ctx, agentID, block)
	})
}

// List returns every entry of the given field.
func (s *Store) List(ctx context.Context, agentID string, field StateField) ([]types.StateItem, error) {
	result, err := s.ListWithMeta(ctx, agentID, field)
	if err != nil {
		return nil, err
	}
	return result.Items, nil
}

// ListWithMeta returns one field's entries together with the block metadata.
// The State tool uses it so a reader can tell a three-day-old entry from one
// written this turn: the state is not injected into the prompt, so freshness
// has to be carried by the read itself.
func (s *Store) ListWithMeta(ctx context.Context, agentID string, field StateField) (types.StateList, error) {
	if err := contextErr(ctx); err != nil {
		return types.StateList{}, err
	}
	blockName := string(field)
	if !validBlock(blockName) {
		return types.StateList{}, fmt.Errorf("state: unsupported field %q", field)
	}
	block, err := s.LoadBlock(ctx, agentID, blockName)
	if err != nil {
		return types.StateList{}, err
	}
	list := types.StateList{
		UpdatedAt: block.UpdatedAt,
		Revision:  block.Revision,
	}
	if field == FieldGoal {
		list.Goal = block.Goal
	} else if goal, goalErr := s.LoadBlock(ctx, agentID, types.StateBlockGoal); goalErr == nil {
		// The goal travels with every read: it is the label that tells the
		// caller whether this block belongs to the task it is doing.
		list.Goal = goal.Goal
	}
	list.Items, err = itemsOf(block, field)
	if err != nil {
		return types.StateList{}, err
	}
	return list, nil
}

// itemsOf projects one block into the entry shape the tool returns.
func itemsOf(block types.StateBlock, field StateField) ([]types.StateItem, error) {
	switch field {
	case FieldGoal:
		if strings.TrimSpace(block.Goal) == "" {
			return nil, nil
		}
		return []types.StateItem{{ID: "goal", Text: block.Goal}}, nil
	case FieldWorkspace:
		items := make([]types.StateItem, 0, len(block.Workspace))
		for _, ref := range block.Workspace {
			items = append(items, types.StateItem{ID: ref.Path, Text: ref.Path + " (" + ref.Revision + ")"})
		}
		return items, nil
	case FieldRecordIDs:
		items := make([]types.StateItem, 0, len(block.RecordIDs))
		for _, value := range block.RecordIDs {
			items = append(items, types.StateItem{ID: value, Text: value})
		}
		return items, nil
	default:
		return block.Items, nil
	}
}

// listItems returns a pointer to the block's item slice for the fields that
// support entry updates.
func listItems(block *types.StateBlock) (*[]types.StateItem, bool) {
	switch block.Name {
	case types.StateBlockConfirmed, types.StateBlockOpenQuestions,
		types.StateBlockDecisions, types.StateBlockNextSteps:
		return &block.Items, true
	default:
		return nil, false
	}
}

// Get returns a single entry by id (or Path for workspace, value for
// record_ids).
func (s *Store) Get(ctx context.Context, agentID string, field StateField, id string) (*types.StateItem, error) {
	items, err := s.List(ctx, agentID, field)
	if err != nil {
		return nil, err
	}
	matches := 0
	var found types.StateItem
	for _, item := range items {
		if item.ID == id {
			matches++
			found = item
		}
	}
	if matches > 1 {
		return nil, fmt.Errorf("state: id %q is ambiguous in %s (%d entries); list the block again", id, field, matches)
	}
	if matches == 1 {
		return &found, nil
	}
	return nil, fmt.Errorf("state: item %q not found in %s", id, field)
}

// SetGoal overwrites the single-valued goal.
func (s *Store) SetGoal(ctx context.Context, agentID, text string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	if err := validateEntryText(FieldGoal, text); err != nil {
		return err
	}
	return s.withBlockLock(agentID, types.StateBlockGoal, func() error {
		block, err := s.LoadBlock(ctx, agentID, types.StateBlockGoal)
		if err != nil {
			return err
		}
		block.Goal = text
		return s.SaveBlock(ctx, agentID, block)
	})
}

// ClearGoal clears the single-valued goal.
func (s *Store) ClearGoal(ctx context.Context, agentID string) error {
	return s.SetGoal(ctx, agentID, "")
}

// Clear removes entries from one block and returns how many were removed. An
// empty status clears the whole block; a status (valid on list blocks) removes
// only entries carrying that status.
func (s *Store) Clear(ctx context.Context, agentID string, field StateField, status string) (int, error) {
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	blockName := string(field)
	if !validBlock(blockName) {
		return 0, fmt.Errorf("state: unsupported field %q", field)
	}
	if field != FieldNextSteps && strings.TrimSpace(status) != "" {
		return 0, fmt.Errorf("state: status only applies to %s", FieldNextSteps)
	}
	count := 0
	err := s.withBlockLock(agentID, blockName, func() error {
		block, err := s.LoadBlock(ctx, agentID, blockName)
		if err != nil {
			return err
		}
		switch field {
		case FieldGoal:
			if block.Goal == "" {
				return nil
			}
			count = 1
			block.Goal = ""
		case FieldWorkspace:
			if len(block.Workspace) == 0 {
				return nil
			}
			count = len(block.Workspace)
			block.Workspace = nil
		case FieldRecordIDs:
			if len(block.RecordIDs) == 0 {
				return nil
			}
			count = len(block.RecordIDs)
			block.RecordIDs = nil
		default:
			if strings.TrimSpace(status) == "" {
				if len(block.Items) == 0 {
					return nil
				}
				count = len(block.Items)
				block.Items = nil
				break
			}
			normalized, err := normalizeStatus(status)
			if err != nil {
				return err
			}
			kept := block.Items[:0]
			removed := 0
			for _, item := range block.Items {
				if item.Status == normalized {
					removed++
					continue
				}
				kept = append(kept, item)
			}
			if removed == 0 {
				return nil
			}
			block.Items = kept
			count = removed
		}
		return s.SaveBlock(ctx, agentID, block)
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}
