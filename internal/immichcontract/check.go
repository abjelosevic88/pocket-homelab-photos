package immichcontract

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// CheckFields checks a JSON answer against field rules "a.b[].c:type|type", where "[]" checks
// every element of an array (and needs at least one), "key?" may be absent, a leading ":" is the
// answer itself and types are string, number, bool, array, object, null, any.
func CheckFields(body []byte, rules []string) []string {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return []string{"answer is not JSON: " + err.Error()}
	}
	var problems []string
	for _, rule := range rules {
		path, types, ok := strings.Cut(rule, ":")
		if !ok {
			problems = append(problems, "bad rule "+rule)
			continue
		}
		problems = append(problems, check(v, splitPath(path), "", strings.Split(types, "|"))...)
	}
	return problems
}

type step struct {
	key      string
	each     bool // key[] : every element
	optional bool
}

func splitPath(p string) []step {
	if p == "" {
		return nil
	}
	var out []step
	for _, part := range strings.Split(p, ".") {
		s := step{}
		if strings.HasSuffix(part, "?") {
			s.optional, part = true, strings.TrimSuffix(part, "?")
		}
		if strings.HasSuffix(part, "[]") {
			s.each, part = true, strings.TrimSuffix(part, "[]")
		}
		s.key = part
		out = append(out, s)
	}
	return out
}

func check(v any, path []step, at string, types []string) []string {
	if len(path) == 0 {
		if !typeIs(v, types) {
			return []string{fmt.Sprintf("%s: is %s, Pocket needs %s", nonEmpty(at, "answer"), typeOf(v), strings.Join(types, " or "))}
		}
		return nil
	}
	s := path[0]
	cur := v
	here := at
	if s.key != "" {
		obj, ok := v.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: is %s, Pocket needs an object with %q", nonEmpty(at, "answer"), typeOf(v), s.key)}
		}
		here = strings.TrimPrefix(at+"."+s.key, ".")
		var present bool
		cur, present = obj[s.key]
		if !present {
			if s.optional {
				return nil
			}
			return []string{here + ": missing"}
		}
	}
	if !s.each {
		return check(cur, path[1:], here, types)
	}
	arr, ok := cur.([]any)
	if !ok {
		if cur == nil && s.optional {
			return nil
		}
		return []string{fmt.Sprintf("%s: is %s, Pocket needs a list", nonEmpty(here, "answer"), typeOf(cur))}
	}
	if len(arr) == 0 {
		return []string{nonEmpty(here, "answer") + ": empty list, so the fields of its items can't be checked"}
	}
	var out []string
	for i, el := range arr {
		out = append(out, check(el, path[1:], here+"["+strconv.Itoa(i)+"]", types)...)
	}
	return out
}

func nonEmpty(s, alt string) string {
	if s == "" {
		return alt
	}
	return s
}

func typeOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "bool"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", v)
}

func typeIs(v any, types []string) bool {
	t := typeOf(v)
	for _, want := range types {
		if want == "any" || want == t {
			return true
		}
	}
	return false
}

// Get reads a simple path ("a.b", "[0].x", "people[0].id") from a JSON value.
func Get(v any, path string) (any, bool) {
	cur := v
	for _, part := range strings.Split(strings.ReplaceAll(path, "[", ".["), ".") {
		if part == "" {
			continue
		}
		if strings.HasPrefix(part, "[") {
			i, err := strconv.Atoi(strings.Trim(part, "[]"))
			arr, ok := cur.([]any)
			if err != nil || !ok || i < 0 || i >= len(arr) {
				return nil, false
			}
			cur = arr[i]
			continue
		}
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = obj[part]; !ok {
			return nil, false
		}
	}
	return cur, true
}
