package agent

import (
	"context"
	"fmt"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// withheldTools returns the tools this agent must not be offered, mapped to the
// reason to report if one is requested anyway.
//
// A tool the posture refuses is withheld so the model is not offered what the
// policy will refuse: otherwise it learns that refusals are noise and keeps
// retrying.
func (t *TurnLoop) withheldTools(ctx context.Context, agent types.AgentConfig, req types.AgentRequest) (map[string]string, error) {
	if t == nil {
		return nil, nil
	}
	withheld := map[string]string{}
	denied := t.deniedToolsFor(ctx)
	for _, name := range agent.Tools.CallableBuiltin() {
		if denied[name] {
			withheld[name] = fmt.Sprintf("this runtime's permissions refuse %s", name)
		}
	}
	return emptyToNil(withheld), nil
}

func emptyToNil(withheld map[string]string) map[string]string {
	if len(withheld) == 0 {
		return nil
	}
	return withheld
}
