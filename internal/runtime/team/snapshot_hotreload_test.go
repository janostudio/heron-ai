package team

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/runtime/call"
	"github.com/heron-ai/heron-engine/internal/skill"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// The Team runtime reads Skills and Rules from the per-Run snapshot, so a
// published reload changes what the next TeamTurn injects — no restart, no
// setter.
func TestTeamRuntimeReadsSkillsAndRulesFromSnapshot(t *testing.T) {
	runner := &blockCapturingRunner{}
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(call.NewAgentExecutor(runner)))

	store := types.NewDefinitionStore(&types.Definitions{
		Agents: map[string]types.AgentConfig{
			"writer": {Name: "writer", Skills: []string{"guide"}, Rules: []string{"tone"}},
		},
		Skills: map[string]types.Skill{
			"guide": {Name: "guide", Description: "old description", Body: "old body", Path: ".agents/skills/guide/SKILL.md"},
		},
		Rules: map[string]types.RuleItem{
			"tone": {ID: "tone", Content: "old tone rule", Scope: types.Scope{Type: "all"}},
		},
	}, "", "")

	runtime := NewRuntime(registry, store)
	runtime.SetSkillInjector(skill.NewSkillInjector())

	run := func() types.TeamTurnResult {
		runner.mu.Lock()
		runner.blocks = nil
		runner.mu.Unlock()
		result, err := runtime.Run(context.Background(), types.TeamTurnRequest{
			FlowSession: types.FlowSession{ID: "fs-1"},
			FlowTurn:    types.FlowTurn{ID: "ft-1"},
			TeamSession: types.TeamSession{ID: "ts-1"},
			TeamTurn:    types.TeamTurn{ID: "tt-1", TeamID: "team-1"},
			Team: types.Team{
				ID: "team-1",
				Calls: map[string]types.Call{
					"work": {ID: "work", Type: types.CallAgent, AgentID: "writer", Responsibility: "do work"},
				},
			},
		})
		require.NoError(t, err)
		return result
	}

	first := run()
	require.Equal(t, types.StopEndTurn, first.Turn.StopReason)
	blocks := runner.blocksOfKind("skills")
	require.Len(t, blocks, 1)
	require.Contains(t, blocks[0].Text, "old description")
	rules := runner.blocksOfKind("rules")
	require.Len(t, rules, 1)
	require.Contains(t, rules[0].Text, "old tone rule")

	// A reload publishes a new tree; the next TeamTurn must see it.
	store.Swap(&types.Definitions{
		Agents: map[string]types.AgentConfig{
			"writer": {Name: "writer", Skills: []string{"guide"}, Rules: []string{"tone"}},
		},
		Skills: map[string]types.Skill{
			"guide": {Name: "guide", Description: "new description", Body: "new body", Path: ".agents/skills/guide/SKILL.md"},
		},
		Rules: map[string]types.RuleItem{
			"tone": {ID: "tone", Content: "new tone rule", Scope: types.Scope{Type: "all"}},
		},
	})

	second := run()
	require.Equal(t, types.StopEndTurn, second.Turn.StopReason)
	blocks = runner.blocksOfKind("skills")
	require.Len(t, blocks, 1)
	require.Contains(t, blocks[0].Text, "new description")
	rules = runner.blocksOfKind("rules")
	require.Len(t, rules, 1)
	require.Contains(t, rules[0].Text, "new tone rule")
}

// Concurrent reloads while TeamTurns are in flight must be race-free (run with
// -race): the snapshot is taken once per Run and passed down to the goroutines.
func TestTeamRuntimeConcurrentReloadAndTurnsAreRaceFree(t *testing.T) {
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(newFakeCallExecutor(types.CallAgent)))

	store := types.NewDefinitionStore(&types.Definitions{
		Agents: map[string]types.AgentConfig{"agent": {Name: "agent", Rules: []string{"r1"}}},
		Rules:  map[string]types.RuleItem{"r1": {ID: "r1", Content: "v0", Scope: types.Scope{Type: "all"}}},
	}, "", "")
	runtime := NewRuntime(registry, store)

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			store.Swap(&types.Definitions{
				Agents: map[string]types.AgentConfig{"agent": {Name: "agent", Rules: []string{"r1"}}},
				Rules:  map[string]types.RuleItem{"r1": {ID: "r1", Content: "v", Scope: types.Scope{Type: "all"}}},
			})
		}
	}()
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runAgentCall(t, runtime, agentCallTeam("review", "agent"))
		}()
	}
	// Give the turns a moment to interleave with the swaps, then stop the swapper.
	for i := 0; i < 200; i++ {
		_ = store.Snapshot()
	}
	close(stop)
	wg.Wait()
}
