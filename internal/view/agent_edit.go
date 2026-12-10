package view

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/heron-ai/heron-engine/internal/definitions"
)

// maxAgentModelPayload bounds the body of a model switch. The request carries
// two short strings; anything larger is not a request this endpoint serves.
const maxAgentModelPayload = 4 << 10

type agentModelUpdate struct {
	Agent string `json:"agent"`
	Model string `json:"model"`
	// Reasoning is the effort level to record under model.reasoning.effort.
	// Empty leaves the file as it is; "off" removes the block.
	Reasoning string `json:"reasoning,omitempty"`
}

// HandleAgentModelUpdate switches one Agent to another registered model.
//
// The write goes to the definition file, not to settings.json: this is the
// author-level answer to "this agent runs that model". A deployment that wants
// to override rather than edit keeps using settings.json's agents section, and
// the two remain distinguishable because the page reports which one won.
//
// The model must already be registered. This endpoint changes which model an
// agent selects; it does not add providers, and a name that is not in the pool
// would produce a definition that fails at its first request instead of at save
// time.
func (h *Handler) HandleAgentModelUpdate(w http.ResponseWriter, r *http.Request) {
	if h.writer == nil {
		http.Error(w, "definitions are not writable in this process", http.StatusServiceUnavailable)
		return
	}

	var update agentModelUpdate
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxAgentModelPayload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&update); err != nil {
		http.Error(w, "invalid model update: "+err.Error(), http.StatusBadRequest)
		return
	}
	agent := strings.TrimSpace(update.Agent)
	model := strings.TrimSpace(update.Model)
	if agent == "" || model == "" {
		http.Error(w, "agent and model are required", http.StatusBadRequest)
		return
	}
	if len(h.modelPool) > 0 && !containsString(h.modelPool, model) {
		http.Error(w, "model "+model+" is not registered in models.json", http.StatusBadRequest)
		return
	}

	if err := h.checkEffort(model, update.Reasoning); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	result, err := h.writer.SetAgentModel(r.Context(), definitions.SetAgentModelRequest{
		Agent:  agent,
		Model:  model,
		Effort: strings.TrimSpace(update.Reasoning),
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	writeJSON(w, map[string]any{
		"updated":   true,
		"agent":     agent,
		"model":     model,
		"reasoning": strings.TrimSpace(update.Reasoning),
		"files":     result.Files,
	})
}

// HandleDefaultModelUpdate switches the workspace default model.
//
// The default is the fallback for agents that declare no model of their own, so
// this write does not change what most deployments run — the page says so. It
// still belongs here because the alternative is an operator editing models.json
// by hand to find out the field was never the one that mattered.
//
// The change takes effect on the next start: the router is built from this file
// once per process, which is the same reason the model pool is not re-read.
func (h *Handler) HandleDefaultModelUpdate(w http.ResponseWriter, r *http.Request) {
	if h.files == nil {
		http.Error(w, "models are not writable in this process", http.StatusServiceUnavailable)
		return
	}
	var update agentModelUpdate
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxAgentModelPayload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&update); err != nil {
		http.Error(w, "invalid model update: "+err.Error(), http.StatusBadRequest)
		return
	}
	model := strings.TrimSpace(update.Model)
	if model == "" {
		http.Error(w, "model is required", http.StatusBadRequest)
		return
	}
	effort := strings.TrimSpace(update.Reasoning)
	if err := h.checkEffort(model, effort); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(h.modelPool) > 0 && !containsString(h.modelPool, model) {
		http.Error(w, "model "+model+" is not registered in models.json", http.StatusBadRequest)
		return
	}

	current, err := h.files.Read(modelsConfigPath)
	if err != nil {
		http.Error(w, "models.json cannot be read: "+err.Error(), http.StatusInternalServerError)
		return
	}
	document := map[string]any{}
	if err := json.Unmarshal(current, &document); err != nil {
		http.Error(w, "models.json is not valid JSON: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if effort != "" {
		if offEffortValue(effort) {
			delete(document, "reasoning")
		} else {
			document["reasoning"] = map[string]any{"effort": effort}
		}
	}
	if existing, _ := document["model"].(string); existing == model && effort == "" {
		// Re-encoding an unchanged file would only reorder its keys: a save that
		// changes nothing must not produce a diff.
		writeJSON(w, map[string]any{"updated": true, "model": model, "restart_required": true,
			"files": []string{}})
		return
	}
	document["model"] = model

	updated, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		http.Error(w, "models.json cannot be encoded: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := h.files.Write(modelsConfigPath, append(updated, '\n')); err != nil {
		http.Error(w, "models.json cannot be written: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// The router was built from the previous value; say so rather than letting the
	// next turn silently run the old default.
	writeJSON(w, map[string]any{
		"updated":          true,
		"model":            model,
		"restart_required": true,
		"files":            []string{modelsConfigPath},
	})
}

// offEffortValue reports the spelling that means "no reasoning" on the default
// model: the page sends it for the option that turns the feature off.
func offEffortValue(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "off", "none", "default":
		return true
	}
	return false
}

// checkEffort refuses an effort the chosen model cannot honour.
//
// The pair is saved together, so this is the only moment where a mismatch can be
// caught cheaply: a level the provider does not accept fails at the first request
// of the next turn, with the model name already several layers away from the page
// that asked for it.
func (h *Handler) checkEffort(model, effort string) error {
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return nil
	}
	profile, ok := h.modelProfiles[model]
	if !ok {
		return nil
	}
	if profile.SupportsReasoning != nil && !*profile.SupportsReasoning {
		return fmt.Errorf("model %s does not take a reasoning effort; leave it unset", model)
	}
	if offEffortValue(effort) {
		if profile.OnlyReasoning {
			return fmt.Errorf("model %s always reasons; it cannot be turned off", model)
		}
		return nil
	}
	if len(profile.ReasoningEfforts) == 0 {
		return nil
	}
	for _, allowed := range profile.ReasoningEfforts {
		if strings.EqualFold(strings.TrimSpace(allowed), effort) {
			return nil
		}
	}
	return fmt.Errorf("model %s accepts %s, not %q",
		model, strings.Join(profile.ReasoningEfforts, "/"), effort)
}
