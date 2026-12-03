package library

import (
	"crypto/rand"
	"errors"
	"math/big"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	hexs  = "0123456789abcdef"
)

func randomFrom(chars string, n int) string {
	b := make([]byte, n)
	for i := range b {
		k, err := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		if err != nil {
			panic(err)
		}
		b[i] = chars[k.Int64()]
	}
	return string(b)
}

func generated(p LibraryParam) string {
	chars := alnum
	if p.Charset == "hex" {
		chars = hexs
	}
	return p.Prefix + randomFrom(chars, p.Generate)
}

func typed(p LibraryParam, v string) (any, error) {
	switch p.Type {
	case "integer":
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return nil, errors.New("must be a whole number")
		}
		return float64(n), nil
	case "number":
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return nil, errors.New("must be a number")
		}
		return f, nil
	case "boolean":
		b, err := strconv.ParseBool(strings.TrimSpace(v))
		if err != nil {
			return nil, errors.New("must be true or false")
		}
		return b, nil
	}
	return v, nil
}

func (m *LibraryManifest) ResolveParams(in map[string]any, prev map[string]string) (map[string]string, error) {
	out := map[string]string{}
	inst := map[string]any{}
	for _, p := range m.ParamList() {
		val, have := "", false
		if raw, ok := in[p.Name]; ok && raw != nil {
			s := scalar(raw)
			if !p.Secret || s != "" || prev[p.Name] == "" {
				val, have = s, true
			}
		}
		if !have {
			if v, ok := prev[p.Name]; ok {
				val, have = v, true
			}
		}
		if !have && p.Default != nil {
			val, have = scalar(p.Default), true
		}
		if (!have || val == "") && p.Generate > 0 {
			val, have = generated(p), true
		}
		if !have || val == "" && p.Type != "string" {
			continue
		}
		if p.Type == "string" && val == "" && !p.Required {
			out[p.Name] = ""
			continue
		}
		if strings.ContainsRune(val, 0) {
			return nil, invalid("params."+p.Name, "contains a NUL byte")
		}
		t, err := typed(p, val)
		if err != nil {
			return nil, invalid("params."+p.Name, "%s", err.Error())
		}
		inst[p.Name] = t
		out[p.Name] = val
	}
	for k := range in {
		found := false
		for _, p := range m.ParamList() {
			if p.Name == k {
				found = true
				break
			}
		}
		if !found {
			return nil, invalid("params."+k, "unknown parameter")
		}
	}
	sch, err := m.schema()
	if err != nil {
		return nil, invalid("params", "%s", err.Error())
	}
	if err := sch.Validate(inst); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			field, msg := leafError(ve)
			return nil, invalid(field, "%s", msg)
		}
		return nil, invalid("params", "%s", err.Error())
	}
	return out, nil
}

func leafError(ve *jsonschema.ValidationError) (string, string) {
	for len(ve.Causes) > 0 {
		ve = ve.Causes[0]
	}
	field := "params"
	if len(ve.InstanceLocation) > 0 {
		field = "params." + ve.InstanceLocation[0]
	}
	msg := ve.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 && strings.HasPrefix(msg, "at '") {
		msg = msg[i+2:]
	}
	if field == "params" {
		if missing := missingProperty(msg); missing != "" {
			return "params." + missing, "required"
		}
	}
	return field, msg
}

func missingProperty(msg string) string {
	const p = "missing property '"
	i := strings.Index(msg, p)
	if i < 0 {
		const ps = "missing properties '"
		if i = strings.Index(msg, ps); i < 0 {
			return ""
		}
		i += len(ps)
	} else {
		i += len(p)
	}
	rest := msg[i:]
	if j := strings.Index(rest, "'"); j >= 0 {
		return rest[:j]
	}
	return ""
}

func secretKeys(m *LibraryManifest) map[string]bool {
	out := map[string]bool{}
	for _, p := range m.ParamList() {
		if p.Secret {
			out[p.Name] = true
		}
	}
	return out
}

func describeParams(m *LibraryManifest, vals map[string]string) map[string]string {
	sec := secretKeys(m)
	out := make(map[string]string, len(vals))
	for k, v := range vals {
		if sec[k] {
			continue
		}
		out[k] = v
	}
	return out
}
