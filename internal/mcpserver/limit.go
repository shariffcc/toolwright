package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// DefaultMaxOutput is [mcp] max_output's default.
const DefaultMaxOutput = 32 << 10

// fit makes res encode to at most limit bytes. While it is too large, the
// largest list anywhere in data is shortened from the end, and the result
// is marked truncated with a hint naming what was cut. If cutting lists is
// not enough, data is dropped. limit <= 0 means no limit.
//
// It works on the decoded JSON (maps and slices), not on the Go structs, so
// it needs no knowledge of any tool.
func fit(res Result, limit int) Result {
	size := encodedSize(res)
	if limit <= 0 || size <= limit {
		return res
	}
	data, err := toGeneric(res.Data)
	if err != nil {
		data = nil
	}

	type cut struct{ from, to int }
	cuts := map[string]*cut{}
	var order []string // paths in the order they were first cut
	dropped := false
	hint := func() string {
		parts := make([]string, 0, len(order)+1)
		for _, name := range order {
			parts = append(parts, fmt.Sprintf("%s cut from %d to %d items", name, cuts[name].from, cuts[name].to))
		}
		if dropped {
			parts = append(parts, "data omitted")
		}
		return fmt.Sprintf("result larger than the %s output limit: %s. Narrow the query "+
			"(a filter, a smaller top or fewer paths) to see the rest.", formatBytes(limit), strings.Join(parts, "; "))
	}

	res.Truncated = true
	for {
		// Measure with the hint in place: it takes room too.
		res.Hint = hint()
		if size = encodedSize(res); size <= limit || dropped {
			return res
		}
		path, ok := largestList(data, nil)
		if !ok {
			data, dropped = nil, true
			res.Data = nil
			continue
		}
		items := get(data, path).([]any)
		// Drop about as many items as the excess needs (at least one), so
		// a long list is cut in a few rounds, not one item at a time.
		perItem := max(1, encodedSize(items)/len(items))
		keep := max(0, len(items)-((size-limit)/perItem+1))
		data = set(data, path, items[:keep])
		res.Data = data

		name := pathString(path)
		if c, seen := cuts[name]; seen {
			c.to = keep
		} else {
			cuts[name] = &cut{from: len(items), to: keep}
			order = append(order, name)
		}
	}
}

func encodedSize(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b)
}

// toGeneric re-decodes v into maps, slices and json.Number (UseNumber keeps
// large integers exact instead of turning them into float64).
func toGeneric(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out any
	err = dec.Decode(&out)
	return out, err
}

// step is one move into a decoded JSON value: a map key, or a list index
// when key is "".
type step struct {
	key   string
	index int
}

// largestList finds the non-empty list with the largest encoding inside v
// (v itself included) and returns the path to it.
func largestList(v any, path []step) ([]step, bool) {
	var best []step
	bestSize := 0
	var walk func(v any, path []step)
	walk = func(v any, path []step) {
		switch x := v.(type) {
		case []any:
			if s := encodedSize(x); len(x) > 0 && s > bestSize {
				best, bestSize = append([]step(nil), path...), s
			}
			for i, item := range x {
				walk(item, append(path, step{index: i}))
			}
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys) // the same choice every time between equal sizes
			for _, k := range keys {
				walk(x[k], append(path, step{key: k}))
			}
		}
	}
	walk(v, path)
	return best, bestSize > 0
}

// get returns the value at path.
func get(v any, path []step) any {
	for _, s := range path {
		if s.key != "" {
			v = v.(map[string]any)[s.key]
		} else {
			v = v.([]any)[s.index]
		}
	}
	return v
}

// set replaces the value at path and returns the (possibly new) root.
// Maps and slices share their contents with every copy, so assigning into
// the parent changes the tree in place.
func set(root any, path []step, val any) any {
	if len(path) == 0 {
		return val
	}
	parent, last := get(root, path[:len(path)-1]), path[len(path)-1]
	if last.key != "" {
		parent.(map[string]any)[last.key] = val
	} else {
		parent.([]any)[last.index] = val
	}
	return root
}

// pathString formats a path as "data.repos[2].files".
func pathString(path []step) string {
	var b strings.Builder
	b.WriteString("data")
	for _, s := range path {
		if s.key != "" {
			b.WriteString("." + s.key)
		} else {
			fmt.Fprintf(&b, "[%d]", s.index)
		}
	}
	return b.String()
}

func formatBytes(n int) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}
