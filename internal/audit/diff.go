package audit

import (
	"encoding/json"
	"reflect"
)

type Change struct {
	From any `json:"from"`
	To   any `json:"to"`
}

func Diff(before, after any, ignore ...string) map[string]Change {
	a, b := toMap(before), toMap(after)
	skip := map[string]bool{}
	for _, k := range ignore {
		skip[k] = true
	}
	out := map[string]Change{}
	for k, v := range b {
		if skip[k] {
			continue
		}
		if old, ok := a[k]; !ok || !reflect.DeepEqual(old, v) {
			out[k] = Change{From: a[k], To: v}
		}
	}
	for k, v := range a {
		if _, ok := b[k]; !ok && !skip[k] {
			out[k] = Change{From: v}
		}
	}
	return out
}

func toMap(v any) map[string]any {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}
