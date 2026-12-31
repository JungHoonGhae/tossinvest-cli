package monitor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"

	"github.com/JungHoonGhae/tossinvest-cli/internal/atomicfile"
)

// Response shapes catch what a probe's single-path Check cannot: any other
// field that disappears, empties or changes type while the status stays 200.
// A shape holds field names and kinds only, never a value, so it can be stored
// and printed. It cannot tell a wrong value from a right one.

// BaselineFile is the baseline's name inside the config directory.
const BaselineFile = "api-shape-baseline.json"

const baselineVersion = 1

// Kinds a field was seen with. Empty containers and strings are kinds of their
// own, and "missing" marks a field that some sibling object did not have.
const (
	kindNull    = "null"
	kindBool    = "bool"
	kindNumber  = "number"
	kindString  = "string"
	kindObject  = "object"
	kindArray   = "array"
	kindMissing = "missing"
	emptyPrefix = "empty_"
)

// Levels of a Change. Emptiness is normal for an account without holdings or a
// closed market, so it is never more than LevelReview.
const (
	LevelChanged = "changed"
	LevelReview  = "review"
)

// dataKey replaces object keys that may be data (account numbers, stock codes,
// dates, names).
const dataKey = "*"

// fieldName matches keys that look like names a developer chose: an ASCII word
// starting in lower case, with at most three digits in a row at one place.
var fieldName = regexp.MustCompile(`^[a-z][A-Za-z_]*(-[a-z]+|[0-9]{1,3}[A-Za-z_]*)?$`)

const maxFieldName = 48

// Shape is the structure of a JSON value, merged over list items.
type Shape struct {
	Kinds  []string          `json:"kinds"`
	Fields map[string]*Shape `json:"fields,omitempty"`
	Items  *Shape            `json:"items,omitempty"`
}

// Change is one difference from the baseline. Kind is missing, missing_in_some,
// null, empty or type_changed.
type Change struct {
	Path  string   `json:"path"`
	Kind  string   `json:"change"`
	Level string   `json:"level"`
	Was   []string `json:"was"`
	Now   []string `json:"now"`
}

// Baseline is the stored normal shape of each probe's response.
type Baseline struct {
	Version int               `json:"version"`
	Probes  map[string]*Shape `json:"probes"`
}

// LoadBaseline returns nil without an error when no baseline was saved.
func LoadBaseline(path string) (*Baseline, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var b Baseline
	if json.Unmarshal(data, &b) != nil || b.Version != baselineVersion {
		return nil, fmt.Errorf("cannot read the response-shape baseline; delete %s and save a new one with `tossctl monitor api --save-baseline`", path)
	}
	return &b, nil
}

// Save writes the baseline readable by its owner only.
func (b *Baseline) Save(path string) error {
	b.Version = baselineVersion
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, append(data, '\n'), 0o600)
}

// Learn adds the shapes of passing probes and returns how many it added.
// Shapes are merged, not replaced: a field once seen empty or absent in a
// normal response is not reported for that again.
func (b *Baseline) Learn(results []Result) int {
	if b.Probes == nil {
		b.Probes = make(map[string]*Shape)
	}
	learned := 0
	for _, r := range results {
		if r.OK && r.shape != nil {
			b.Probes[r.Probe.Name] = mergeShapes(b.Probes[r.Probe.Name], r.shape)
			learned++
		}
	}
	return learned
}

// Compare fills in each result's Changes and returns how many responses had a
// baseline to compare with. A nil baseline compares nothing.
func (b *Baseline) Compare(results []Result) int {
	if b == nil {
		return 0
	}
	compared := 0
	for i := range results {
		base := b.Probes[results[i].Probe.Name]
		if base == nil || results[i].shape == nil {
			continue
		}
		results[i].Changes = compareShapes(base, results[i].shape)
		compared++
	}
	return compared
}

// shapeOf returns nil when body is not JSON.
func shapeOf(body []byte) *Shape {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return nil
	}
	return valueShape(v)
}

func valueShape(v any) *Shape {
	switch v := v.(type) {
	case nil:
		return &Shape{Kinds: []string{kindNull}}
	case bool:
		return &Shape{Kinds: []string{kindBool}}
	case float64:
		return &Shape{Kinds: []string{kindNumber}}
	case string:
		if v == "" {
			return &Shape{Kinds: []string{emptyPrefix + kindString}}
		}
		return &Shape{Kinds: []string{kindString}}
	case []any:
		if len(v) == 0 {
			return &Shape{Kinds: []string{emptyPrefix + kindArray}}
		}
		s := &Shape{Kinds: []string{kindArray}}
		for _, item := range v {
			s.Items = mergeShapes(s.Items, valueShape(item))
		}
		return s
	case map[string]any:
		if len(v) == 0 {
			return &Shape{Kinds: []string{emptyPrefix + kindObject}}
		}
		s := &Shape{Kinds: []string{kindObject}, Fields: make(map[string]*Shape)}
		// One data-like key means the object is a map, so its other keys may be
		// data as well.
		isMap := false
		for key := range v {
			isMap = isMap || len(key) > maxFieldName || !fieldName.MatchString(key)
		}
		for key, value := range v {
			if isMap {
				key = dataKey
			}
			s.Fields[key] = mergeShapes(s.Fields[key], valueShape(value))
		}
		return s
	}
	return nil // encoding/json produces no other type
}

func mergeShapes(a, b *Shape) *Shape {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	out := &Shape{Kinds: mergeKinds(a.Kinds, b.Kinds), Items: mergeShapes(a.Items, b.Items)}
	bothObjects := a.has(kindObject) && b.has(kindObject)
	for _, name := range fieldNames(a, b) {
		field := mergeShapes(a.Fields[name], b.Fields[name])
		if bothObjects && name != dataKey && (a.Fields[name] == nil || b.Fields[name] == nil) {
			field = &Shape{Kinds: mergeKinds(field.Kinds, []string{kindMissing}), Fields: field.Fields, Items: field.Items}
		}
		if out.Fields == nil {
			out.Fields = make(map[string]*Shape)
		}
		out.Fields[name] = field
	}
	return out
}

func mergeKinds(a, b []string) []string {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

func fieldNames(shapes ...*Shape) []string {
	names := make(map[string]bool)
	for _, s := range shapes {
		for name := range s.Fields {
			names[name] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}

func (s *Shape) has(kind string) bool { return slices.Contains(s.Kinds, kind) }

// types lists the JSON types seen, counting an empty string, list or object as
// its type and leaving out null and missing.
func (s *Shape) types() []string {
	var out []string
	for _, kind := range []string{kindArray, kindBool, kindNumber, kindObject, kindString} {
		if s.has(kind) || s.has(emptyPrefix+kind) {
			out = append(out, kind)
		}
	}
	return out
}

func compareShapes(base, now *Shape) []Change { return appendChanges(nil, "", base, now) }

func appendChanges(out []Change, path string, base, now *Shape) []Change {
	add := func(kind, level string) {
		shown := path
		if shown == "" {
			shown = "$"
		}
		out = append(out, Change{Path: shown, Kind: kind, Level: level, Was: base.Kinds, Now: now.Kinds})
	}

	was, is := base.types(), now.types()
	switch {
	case len(was) == 0: // only ever null: nothing to compare with
	case len(is) == 0:
		if now.has(kindNull) && !base.has(kindNull) {
			add(kindNull, LevelReview)
		}
	case slices.ContainsFunc(is, func(t string) bool { return !slices.Contains(was, t) }):
		add("type_changed", LevelChanged)
	default:
		for _, t := range is {
			if empty := emptyPrefix + t; now.has(empty) && !now.has(t) && !base.has(empty) {
				add("empty", LevelReview)
			}
		}
	}

	if base.Items != nil && now.Items != nil {
		out = appendChanges(out, path+"[]", base.Items, now.Items)
	}
	if !base.has(kindObject) || !now.has(kindObject) {
		return out
	}
	for _, name := range fieldNames(base) {
		child := name
		if path != "" {
			child = path + "." + name
		}
		before, after := base.Fields[name], now.Fields[name]
		if after == nil {
			// A map has no fixed keys, so nothing in it can go missing.
			if name == dataKey || now.Fields[dataKey] != nil || before.has(kindMissing) {
				continue
			}
			level := LevelReview
			if len(before.types()) > 0 {
				level = LevelChanged
			}
			out = append(out, Change{Path: child, Kind: "missing", Level: level, Was: before.Kinds, Now: []string{kindMissing}})
			continue
		}
		if after.has(kindMissing) && !before.has(kindMissing) {
			out = append(out, Change{Path: child, Kind: "missing_in_some", Level: LevelReview, Was: before.Kinds, Now: after.Kinds})
		}
		out = appendChanges(out, child, before, after)
	}
	return out
}
