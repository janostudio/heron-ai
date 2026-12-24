package flow

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func newCronTestRuntime(t *testing.T) (*Runtime, string) {
	t.Helper()
	root := t.TempDir()
	r := NewRuntime(nil, nil, nil, nil)
	r.SetCronRoot(root)
	t.Cleanup(r.Stop)
	return r, root
}

func TestCronClaimIsExclusive(t *testing.T) {
	r, _ := newCronTestRuntime(t)
	at := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	first, err := r.claimCronOccurrence("daily-review", at)
	if err != nil {
		t.Fatal(err)
	}
	if !first {
		t.Fatal("first claim should succeed")
	}
	second, err := r.claimCronOccurrence("daily-review", at)
	if err != nil {
		t.Fatal(err)
	}
	if second {
		t.Fatal("second claim of the same occurrence must be refused")
	}
	// A different occurrence is a different claim.
	third, err := r.claimCronOccurrence("daily-review", at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !third {
		t.Fatal("a later occurrence should be claimable")
	}
}

func TestCronLeaderElection(t *testing.T) {
	r1, root := newCronTestRuntime(t)
	r2 := NewRuntime(nil, nil, nil, nil)
	r2.SetCronRoot(root)
	t.Cleanup(r2.Stop)

	now := time.Now().UTC()
	leader, err := r1.acquireCronLeader(now)
	if err != nil {
		t.Fatal(err)
	}
	if !r1.cronLeadershipHeld(leader.Token) {
		t.Fatal("holder should see its own lock")
	}
	if _, err := r2.acquireCronLeader(now); err == nil {
		t.Fatal("a second process must not acquire a live lock")
	}

	// Expire the heartbeat: the next acquirer takes the lock over.
	stale := *leader
	stale.HeartbeatAt = now.Add(-2 * cronLeaderLease)
	encoded, _ := json.Marshal(&stale)
	if err := os.WriteFile(r1.cronLeaderPath(), encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.acquireCronLeader(now); err != nil {
		t.Fatalf("expired lock should be stolen: %v", err)
	}
	if r1.cronLeadershipHeld(leader.Token) {
		t.Fatal("old token must not be treated as held after takeover")
	}
}

func TestCronStateRoundTrip(t *testing.T) {
	r, root := newCronTestRuntime(t)
	r.updateCronState("daily-review", func(st *cronRuntimeState) {
		st.SessionID = "fs_test_session"
		st.LastStatus = "ok"
		st.NextFireAt = "2026-12-22T00:00:00Z"
	})

	reloaded := NewRuntime(nil, nil, nil, nil)
	reloaded.SetCronRoot(root)
	t.Cleanup(reloaded.Stop)
	reloaded.cronMu.Lock()
	reloaded.loadCronStateLocked()
	state := reloaded.cronState.Crons["daily-review"]
	reloaded.cronMu.Unlock()
	if state == nil {
		t.Fatal("state entry was not persisted")
	}
	if state.SessionID != "fs_test_session" || state.LastStatus != "ok" || state.NextFireAt != "2026-12-22T00:00:00Z" {
		t.Fatalf("state = %+v", state)
	}
	if got := reloaded.cronSessionID("daily-review"); got != "fs_test_session" {
		t.Fatalf("session id = %q", got)
	}
}

func TestCronBlocksCarryScheduleAndPrompt(t *testing.T) {
	spec := types.CronSpec{ID: "daily-review", Expr: "0 0 8 * * *", Timezone: "Asia/Shanghai", Prompt: "review the day"}
	scheduled := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	now := scheduled.Add(3 * time.Second)
	blocks := cronBlocks(spec, scheduled, now)
	if len(blocks) != 1 {
		t.Fatalf("blocks = %d, want 1", len(blocks))
	}
	if blocks[0].Kind != "cron_note" || blocks[0].Placement != "system" {
		t.Fatalf("block = %+v", blocks[0])
	}
	for _, want := range []string{"daily-review", "0 0 8 * * *", "Asia/Shanghai", "review the day", "3s"} {
		if !strings.Contains(blocks[0].Text, want) {
			t.Fatalf("block text missing %q: %s", want, blocks[0].Text)
		}
	}
}

func TestStartupCronMissesMarked(t *testing.T) {
	r, root := newCronTestRuntime(t)
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	planned := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	r.updateCronState("daily-review", func(st *cronRuntimeState) {
		st.NextFireAt = planned.Format(time.RFC3339)
		st.LastStatus = "ok"
		st.SessionID = "fs_test_session"
	})
	defs := &types.Definitions{
		Flow:  types.Flow{ID: "test-flow", EntryTeamID: "main", Teams: map[string]types.FlowTeamBinding{"main": {ID: "main", TeamID: "main"}}},
		Crons: []types.CronSpec{{ID: "daily-review", Expr: "0 0 8 * * *", Prompt: "review"}},
	}
	r.recordStartupCronMisses(defs, now)
	r.cronMu.Lock()
	r.loadCronStateLocked()
	state := *r.cronState.Crons["daily-review"]
	r.cronMu.Unlock()
	if state.LastStatus != "missed" || state.LastError != "engine_down" {
		t.Fatalf("state = %+v, want missed/engine_down", state)
	}

	// A claim left behind makes the reason crashed_during_fire.
	r2, root2 := newCronTestRuntime(t)
	if _, err := r2.claimCronOccurrence("daily-review", planned); err != nil {
		t.Fatal(err)
	}
	r2.updateCronState("daily-review", func(st *cronRuntimeState) {
		st.NextFireAt = planned.Format(time.RFC3339)
		st.LastStatus = "firing"
	})
	r2.recordStartupCronMisses(defs, now)
	r2.cronMu.Lock()
	r2.loadCronStateLocked()
	state2 := *r2.cronState.Crons["daily-review"]
	r2.cronMu.Unlock()
	if state2.LastStatus != "missed" || state2.LastError != "crashed_during_fire" {
		t.Fatalf("state = %+v, want missed/crashed_during_fire", state2)
	}
	_ = root
	_ = root2
}
