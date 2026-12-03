package envvars

import (
	"errors"
	"fmt"
	"testing"
)

type fieldErr struct{ field, msg string }

func (e *fieldErr) Error() string { return e.field + ": " + e.msg }

func invalid(field, format string, args ...any) error {
	return &fieldErr{field, fmt.Sprintf(format, args...)}
}

func str(s string) *string { return &s }

func TestMergeEditSequence(t *testing.T) {
	var env []Entry
	steps := []struct {
		name  string
		in    []EnvVarInput
		field string
		want  []Entry
	}{
		{
			"create",
			[]EnvVarInput{{Key: "TOKEN", Value: str("s3cret"), Secret: true}, {Key: "MODE", Value: str("prod")}},
			"",
			[]Entry{{"TOKEN", "s3cret", true}, {"MODE", "prod", false}},
		},
		{
			"save untouched",
			[]EnvVarInput{{Key: "TOKEN", Secret: true}, {Key: "MODE", Value: str("prod")}},
			"",
			[]Entry{{"TOKEN", "s3cret", true}, {"MODE", "prod", false}},
		},
		{
			"secret to plain without a value",
			[]EnvVarInput{{Key: "TOKEN"}, {Key: "MODE", Value: str("prod")}},
			"env[0].value", nil,
		},
		{
			"new key without a value",
			[]EnvVarInput{{Key: "TOKEN", Secret: true}, {Key: "NEW"}},
			"env[1].value", nil,
		},
		{
			"plain to secret keeps the value",
			[]EnvVarInput{{Key: "TOKEN", Secret: true}, {Key: "MODE", Secret: true}},
			"",
			[]Entry{{"TOKEN", "s3cret", true}, {"MODE", "prod", true}},
		},
		{
			"secret to plain with a value",
			[]EnvVarInput{{Key: "MODE", Value: str("dev")}},
			"",
			[]Entry{{"MODE", "dev", false}},
		},
		{
			"removed key is gone",
			[]EnvVarInput{{Key: "MODE"}, {Key: "TOKEN"}},
			"env[1].value", nil,
		},
	}
	for _, st := range steps {
		got, err := Merge(env, st.in, invalid)
		if st.field != "" {
			var fe *fieldErr
			if !errors.As(err, &fe) || fe.field != st.field {
				t.Fatalf("%s: error %v, want field %s", st.name, err, st.field)
			}
			continue
		}
		if err != nil || fmt.Sprint(got) != fmt.Sprint(st.want) {
			t.Fatalf("%s: %v %v, want %v", st.name, got, err, st.want)
		}
		env = got
		for _, item := range Items(env) {
			if item.Secret && item.Value != "" {
				t.Fatalf("%s: secret %s returned", st.name, item.Key)
			}
		}
	}
}
