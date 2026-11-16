package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// The short forms of zgap.yaml (a var as its default or null, a sum as a
// string, an action as its command) decode here, and encode back to the
// short form when nothing else is set. The YAML methods use the
// func(any) error signature yaml packages call, so spec needs no YAML
// module.

type varFields Var
type actionFields Action

func strictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func isNull(b []byte) bool { return bytes.Equal(bytes.TrimSpace(b), []byte("null")) }

func isString(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '"'
}

func (v Var) short() (any, bool) {
	switch {
	case v.Description != "":
		return nil, false
	case v.Required:
		return nil, true
	}
	return v.Default, true
}

// MarshalJSON writes the short form when it can.
func (v Var) MarshalJSON() ([]byte, error) {
	if s, ok := v.short(); ok {
		return json.Marshal(s)
	}
	return json.Marshal(varFields(v))
}

// MarshalYAML writes the short form when it can.
func (v Var) MarshalYAML() (any, error) {
	if s, ok := v.short(); ok {
		return s, nil
	}
	return varFields(v), nil
}

func (v *Var) UnmarshalJSON(b []byte) error {
	switch {
	case isNull(b):
		*v = Var{Required: true}
		return nil
	case isString(b):
		*v = Var{}
		return json.Unmarshal(b, &v.Default)
	}
	var f varFields
	if err := strictJSON(b, &f); err != nil {
		return err
	}
	*v = Var(f)
	return nil
}

// UnmarshalYAML takes a default or the full mapping; null is Vars' to
// read.
func (v *Var) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err == nil {
		*v = Var{Default: s}
		return nil
	}
	var f varFields
	if err := unmarshal(&f); err != nil {
		return err
	}
	*v = Var(f)
	return nil
}

func (vs *Vars) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := Vars{}
	for k, r := range raw {
		var v Var
		if err := v.UnmarshalJSON(r); err != nil {
			return fmt.Errorf("vars: %s: %w", k, err)
		}
		out[k] = v
	}
	*vs = out
	return nil
}

// UnmarshalYAML reads a null var (NAME:) as required.
func (vs *Vars) UnmarshalYAML(unmarshal func(any) error) error {
	var raw map[string]*Var
	if err := unmarshal(&raw); err != nil {
		return err
	}
	out := Vars{}
	for k, v := range raw {
		if v == nil {
			v = &Var{Required: true}
		}
		out[k] = *v
	}
	*vs = out
	return nil
}

func (s Sums) short() (string, bool) {
	v, ok := s[""]
	return v, ok && len(s) == 1
}

func (s Sums) MarshalJSON() ([]byte, error) {
	if v, ok := s.short(); ok {
		return json.Marshal(v)
	}
	return json.Marshal(map[string]string(s))
}

func (s Sums) MarshalYAML() (any, error) {
	if v, ok := s.short(); ok {
		return v, nil
	}
	return map[string]string(s), nil
}

func (s *Sums) UnmarshalJSON(b []byte) error {
	if isString(b) {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = Sum(v)
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	*s = m
	return nil
}

func (s *Sums) UnmarshalYAML(unmarshal func(any) error) error {
	var v string
	if err := unmarshal(&v); err == nil {
		*s = Sum(v)
		return nil
	}
	var m map[string]string
	if err := unmarshal(&m); err != nil {
		return err
	}
	*s = m
	return nil
}

func (a Action) MarshalJSON() ([]byte, error) {
	if a == (Action{Run: a.Run}) {
		return json.Marshal(a.Run)
	}
	return json.Marshal(actionFields(a))
}

func (a Action) MarshalYAML() (any, error) {
	if a == (Action{Run: a.Run}) {
		return a.Run, nil
	}
	return actionFields(a), nil
}

func (a *Action) UnmarshalJSON(b []byte) error {
	if isString(b) {
		*a = Action{}
		return json.Unmarshal(b, &a.Run)
	}
	var f actionFields
	if err := strictJSON(b, &f); err != nil {
		return err
	}
	*a = Action(f)
	return nil
}

func (a *Action) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err == nil {
		*a = Action{Run: s}
		return nil
	}
	var f actionFields
	if err := unmarshal(&f); err != nil {
		return err
	}
	*a = Action(f)
	return nil
}
