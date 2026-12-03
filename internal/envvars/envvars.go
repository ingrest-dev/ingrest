package envvars

import "fmt"

type EnvVarItem struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty" doc:"Empty for secrets"`
	Secret bool   `json:"secret"`
}

type EnvVarInput struct {
	Key    string  `json:"key" minLength:"1" maxLength:"128"`
	Value  *string `json:"value,omitempty" maxLength:"65536" doc:"Omit to keep the stored value of an existing variable"`
	Secret bool    `json:"secret,omitempty" doc:"Secret values are never returned; cron also masks them in run output"`
}

type Entry struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

type Invalid func(field, format string, args ...any) error

func Merge(old []Entry, in []EnvVarInput, invalid Invalid) ([]Entry, error) {
	prev := map[string]Entry{}
	for _, e := range old {
		prev[e.Key] = e
	}
	out := make([]Entry, 0, len(in))
	for i, e := range in {
		p, kept := prev[e.Key]
		switch {
		case e.Value != nil:
			out = append(out, Entry{Key: e.Key, Value: *e.Value, Secret: e.Secret})
		case kept:
			if p.Secret && !e.Secret {
				return nil, invalid(fmt.Sprintf("env[%d].value", i), "enter a new value to make %s a plain variable", e.Key)
			}
			out = append(out, Entry{Key: e.Key, Value: p.Value, Secret: e.Secret})
		default:
			return nil, invalid(fmt.Sprintf("env[%d].value", i), "enter a value")
		}
	}
	return out, nil
}

func Items(env []Entry) []EnvVarItem {
	out := make([]EnvVarItem, 0, len(env))
	for _, e := range env {
		item := EnvVarItem{Key: e.Key, Secret: e.Secret}
		if !e.Secret {
			item.Value = e.Value
		}
		out = append(out, item)
	}
	return out
}
