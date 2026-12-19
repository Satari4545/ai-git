package testutil

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// The Agent Trace v0.1.0 record schema, copied unmodified from
// https://agent-trace.dev/schemas/v1/trace-record.json (CC BY 4.0; see
// testdata/agent-trace/NOTICE).
//
//go:embed testdata/agent-trace/trace-record.schema.json
var agentTraceSchema []byte

// ValidateAgentTraceRecord validates one JSON value against the published
// Agent Trace record schema.
//
// The validator implements exactly the JSON Schema keywords that schema
// uses, with formats asserted, and fails on any other keyword, so a new
// schema revision cannot pass by being half understood.
func ValidateAgentTraceRecord(record []byte) error {
	var schema map[string]any
	if err := json.Unmarshal(agentTraceSchema, &schema); err != nil {
		return fmt.Errorf("vendored Agent Trace schema is not JSON: %w", err)
	}
	instance, err := decodeOneJSONValue(record)
	if err != nil {
		return err
	}
	v := schemaValidator{root: schema}
	return v.validate(schema, instance, "record")
}

func decodeOneJSONValue(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("not JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

type schemaValidator struct {
	root map[string]any
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (v schemaValidator) validate(schema map[string]any, inst any, at string) error {
	keys := make([]string, 0, len(schema))
	for k := range schema {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, key := range keys {
		val := schema[key]
		switch key {
		case "$schema", "$id", "title", "description", "definitions", "$defs":
			// Annotations and definition containers.
		case "$ref":
			target, err := v.resolve(val)
			if err != nil {
				return err
			}
			if err := v.validate(target, inst, at); err != nil {
				return err
			}
		case "type":
			if err := checkType(val, inst, at); err != nil {
				return err
			}
		case "properties":
			obj, ok := inst.(map[string]any)
			if !ok {
				continue
			}
			props, _ := val.(map[string]any)
			names := make([]string, 0, len(props))
			for name := range props {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				child, present := obj[name]
				if !present {
					continue
				}
				sub, ok := props[name].(map[string]any)
				if !ok {
					return fmt.Errorf("schema: properties.%s is not a schema", name)
				}
				if err := v.validate(sub, child, at+"."+name); err != nil {
					return err
				}
			}
		case "required":
			obj, ok := inst.(map[string]any)
			if !ok {
				continue
			}
			list, _ := val.([]any)
			for _, name := range list {
				if _, present := obj[name.(string)]; !present {
					return fmt.Errorf("%s: missing required property %q", at, name)
				}
			}
		case "additionalProperties":
			obj, ok := inst.(map[string]any)
			if !ok {
				continue
			}
			props, _ := schema["properties"].(map[string]any)
			var extra []string
			for name := range obj {
				if _, known := props[name]; !known {
					extra = append(extra, name)
				}
			}
			sort.Strings(extra)
			for _, name := range extra {
				switch ap := val.(type) {
				case bool:
					if !ap {
						return fmt.Errorf("%s: property %q is not allowed", at, name)
					}
				case map[string]any:
					if err := v.validate(ap, obj[name], at+"."+name); err != nil {
						return err
					}
				default:
					return fmt.Errorf("schema: additionalProperties at %s is neither a boolean nor a schema", at)
				}
			}
		case "items":
			arr, ok := inst.([]any)
			if !ok {
				continue
			}
			sub, ok := val.(map[string]any)
			if !ok {
				return fmt.Errorf("schema: items at %s is not a schema", at)
			}
			for i, item := range arr {
				if err := v.validate(sub, item, fmt.Sprintf("%s[%d]", at, i)); err != nil {
					return err
				}
			}
		case "enum":
			list, _ := val.([]any)
			found := false
			for _, option := range list {
				if reflect.DeepEqual(option, inst) {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("%s: %v is not one of %v", at, inst, list)
			}
		case "pattern":
			s, ok := inst.(string)
			if !ok {
				continue
			}
			re, err := regexp.Compile(val.(string))
			if err != nil {
				return fmt.Errorf("schema: pattern %q: %w", val, err)
			}
			if !re.MatchString(s) {
				return fmt.Errorf("%s: %q does not match %s", at, s, val)
			}
		case "format":
			s, ok := inst.(string)
			if !ok {
				continue
			}
			if err := checkFormat(val.(string), s, at); err != nil {
				return err
			}
		case "minimum":
			n, ok := inst.(json.Number)
			if !ok {
				continue
			}
			if numberLess(n, val) {
				return fmt.Errorf("%s: %s is less than the minimum %v", at, n, val)
			}
		case "maxLength":
			s, ok := inst.(string)
			if !ok {
				continue
			}
			if max, _ := val.(float64); float64(utf8.RuneCountInString(s)) > max {
				return fmt.Errorf("%s: longer than %v characters", at, max)
			}
		default:
			return fmt.Errorf("schema keyword %q at %s is not supported by this validator", key, at)
		}
	}
	return nil
}

// resolve follows a local "#/a/b" reference from the schema root.
func (v schemaValidator) resolve(ref any) (map[string]any, error) {
	s, _ := ref.(string)
	if !strings.HasPrefix(s, "#/") {
		return nil, fmt.Errorf("schema: only local $ref is supported, got %q", s)
	}
	var node any = v.root
	for _, part := range strings.Split(strings.TrimPrefix(s, "#/"), "/") {
		obj, ok := node.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("schema: $ref %q does not resolve", s)
		}
		node = obj[part]
	}
	target, ok := node.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("schema: $ref %q does not resolve to a schema", s)
	}
	return target, nil
}

func checkType(want any, inst any, at string) error {
	name, _ := want.(string)
	ok := false
	switch name {
	case "object":
		_, ok = inst.(map[string]any)
	case "array":
		_, ok = inst.([]any)
	case "string":
		_, ok = inst.(string)
	case "boolean":
		_, ok = inst.(bool)
	case "null":
		ok = inst == nil
	case "number":
		_, ok = inst.(json.Number)
	case "integer":
		if n, isNum := inst.(json.Number); isNum {
			r, valid := new(big.Rat).SetString(n.String())
			ok = valid && r.IsInt()
		}
	default:
		return fmt.Errorf("schema: type %v at %s is not supported", want, at)
	}
	if !ok {
		return fmt.Errorf("%s: want %s, got %T", at, name, inst)
	}
	return nil
}

func checkFormat(format, s, at string) error {
	switch format {
	case "uuid":
		if !uuidRe.MatchString(s) {
			return fmt.Errorf("%s: %q is not a UUID", at, s)
		}
	case "date-time":
		if _, err := time.Parse(time.RFC3339, s); err != nil {
			return fmt.Errorf("%s: %q is not an RFC 3339 date-time", at, s)
		}
	case "uri":
		if u, err := url.Parse(s); err != nil || u.Scheme == "" {
			return fmt.Errorf("%s: %q is not an absolute URI", at, s)
		}
	default:
		return fmt.Errorf("schema: format %q at %s is not supported", format, at)
	}
	return nil
}

func numberLess(n json.Number, limit any) bool {
	have, ok := new(big.Rat).SetString(n.String())
	if !ok {
		return true
	}
	want, ok := new(big.Rat).SetString(fmt.Sprint(limit))
	if !ok {
		return true
	}
	return have.Cmp(want) < 0
}
