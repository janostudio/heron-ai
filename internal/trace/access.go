package trace

import (
	"encoding/json"
	"time"
)

// The event payload is a map[string]any carrying nested values. Two shapes reach
// this package:
//
//   - events read back from the JSONL files, where every nested value is already a
//     map[string]any with numbers as float64;
//   - events handed over in memory by the live runtime, where the nested value is
//     the typed struct (types.TeamTurn, types.TokenUsage, …).
//
// The readers below take either, because a trace that only worked for one of the
// two would silently lose half its rows depending on where it was asked.

// objectOf returns a nested object by key, normalising a typed value through JSON.
func objectOf(payload map[string]any, key string) map[string]any {
	if payload == nil {
		return nil
	}
	value, ok := payload[key]
	if !ok || value == nil {
		return nil
	}
	if object, ok := value.(map[string]any); ok {
		return object
	}
	if pointer, ok := value.(*map[string]any); ok {
		if pointer == nil {
			return nil
		}
		return *pointer
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil
	}
	return out
}

func objString(object map[string]any, key string) string {
	if object == nil {
		return ""
	}
	value, _ := object[key].(string)
	return value
}

func objInt(object map[string]any, key string) int {
	if object == nil {
		return 0
	}
	return intOf(object[key])
}

func objTime(object map[string]any, key string) (time.Time, bool) {
	if object == nil {
		return time.Time{}, false
	}
	return timeOf(object[key])
}

func fieldString(payload map[string]any, key string) string {
	if payload == nil {
		return ""
	}
	value, _ := payload[key].(string)
	return value
}

func fieldInt(payload map[string]any, key string) int {
	if payload == nil {
		return 0
	}
	return intOf(payload[key])
}

// fieldTime returns the timestamp under key, or nil when it is absent or unusable.
func fieldTime(payload map[string]any, key string) *time.Time {
	if payload == nil {
		return nil
	}
	parsed, ok := timeOf(payload[key])
	if !ok {
		return nil
	}
	return &parsed
}

func intOf(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return 0
		}
		return int(parsed)
	}
	return 0
}

func timeOf(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case time.Time:
		if typed.IsZero() {
			return time.Time{}, false
		}
		return typed, true
	case *time.Time:
		if typed == nil || typed.IsZero() {
			return time.Time{}, false
		}
		return *typed, true
	case string:
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, err := time.Parse(layout, typed); err == nil {
				return parsed, true
			}
		}
	}
	return time.Time{}, false
}
