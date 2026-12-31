package model

import (
	"bytes"
	"encoding/json"
	"reflect"
)

// Patch changes the fields of v that change names (RFC 7386, but null stays null). A list is replaced
// as a whole. json.Unmarshal alone would keep parts of the old list.
func Patch(v any, change []byte) error {
	now, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var old, more any
	if err := number(now, &old); err != nil {
		return err
	}
	if err := number(change, &more); err != nil {
		return err
	}
	if _, ok := more.(map[string]any); !ok {
		return invalid("", "send a JSON object")
	}
	text, err := json.Marshal(merge(old, more))
	if err != nil {
		return err
	}
	reflect.ValueOf(v).Elem().SetZero()
	d := json.NewDecoder(bytes.NewReader(text))
	d.DisallowUnknownFields() // an agent that misspells a setting must hear about it
	return d.Decode(v)
}

func number(text []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(text))
	d.UseNumber()
	return d.Decode(v)
}

func merge(old, more any) any {
	a, ok1 := old.(map[string]any)
	b, ok2 := more.(map[string]any)
	if !ok1 || !ok2 {
		return more
	}
	for key, value := range b {
		a[key] = merge(a[key], value)
	}
	return a
}
