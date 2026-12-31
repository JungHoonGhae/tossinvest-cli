package output

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode"
)

type Format string

const (
	FormatTable Format = "table"
	FormatJSON  Format = "json"
	FormatCSV   Format = "csv"
)

func ParseFormat(value string) (Format, error) {
	format := Format(strings.ToLower(strings.TrimSpace(value)))

	switch format {
	case FormatTable, FormatJSON, FormatCSV:
		return format, nil
	default:
		return "", fmt.Errorf("unsupported output format %q; expected one of: table, json, csv", value)
	}
}

// ForTable returns data with every string in it made safe for a terminal, so
// text from the server cannot send escape sequences, add a line that looks like
// ours, or reorder what is shown. JSON and CSV keep the original values.
//
// Call it before rendering, not on the rendered text: afterwards the colours
// and line breaks this program adds cannot be told from the server's.
func ForTable[T any](format Format, data T) T {
	if format != FormatTable {
		return data
	}
	v := reflect.ValueOf(&data).Elem()
	v.Set(withoutControlsIn(v))
	return data
}

// withoutControlsIn copies v, applying withoutControls to its strings. The
// caller's data is never modified.
func withoutControlsIn(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	out.Set(v)
	switch v.Kind() {
	case reflect.String:
		out.SetString(withoutControls(v.String()))
	case reflect.Pointer:
		if !v.IsNil() {
			out.Set(reflect.New(v.Type().Elem()))
			out.Elem().Set(withoutControlsIn(v.Elem()))
		}
	case reflect.Interface:
		if !v.IsNil() {
			out.Set(withoutControlsIn(v.Elem()))
		}
	case reflect.Slice:
		if !v.IsNil() {
			out.Set(reflect.MakeSlice(v.Type(), v.Len(), v.Len()))
			for i := range v.Len() {
				out.Index(i).Set(withoutControlsIn(v.Index(i)))
			}
		}
	case reflect.Array:
		for i := range v.Len() {
			out.Index(i).Set(withoutControlsIn(v.Index(i)))
		}
	case reflect.Map:
		if !v.IsNil() {
			out.Set(reflect.MakeMapWithSize(v.Type(), v.Len()))
			for it := v.MapRange(); it.Next(); {
				out.SetMapIndex(withoutControlsIn(it.Key()), withoutControlsIn(it.Value()))
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				out.Field(i).Set(withoutControlsIn(v.Field(i)))
			}
		}
	}
	return out
}

// withoutControls turns control characters and line separators into spaces and
// drops bidirectional controls, which have no width. Joiners used by emoji stay.
func withoutControls(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r), r == '\u2028', r == '\u2029':
			return ' '
		case unicode.Is(unicode.Bidi_Control, r):
			return -1
		}
		return r
	}, text)
}

// WriteJSON is writeJSON for callers outside this package. `tossctl ops` is a
// machine surface fixed to JSON regardless of --output, so it renders through
// here rather than growing its own encoder with a different indent.
func WriteJSON(w io.Writer, v any) error { return writeJSON(w, v) }

// writeJSON renders v as the CLI's canonical JSON: two-space indent, one
// trailing newline (Encode adds it). Every FormatJSON branch goes through
// here, so the indent is decided once rather than per formatter.
// writeCSV writes a header row followed by data rows.
//
// Every CSV branch in this package was doing this by hand: construct a
// csv.Writer, write the header, loop the rows, Flush, then surface Error().
// Spread across ~40 copies, each one had to remember that Flush does not report
// failures — cw.Error() does — and a copy that forgets truncates output
// silently instead of failing.
//
// The table branch deliberately keeps its own rendering: most writers print
// prose around the table (empty-state lines, totals, warnings), and folding
// that in would widen this seam until it stopped paying for itself.
func writeCSV(w io.Writer, header []string, rows [][]string) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(header); err != nil {
		return err
	}
	for _, row := range rows {
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func writeJSON(w io.Writer, v any) error {
	options := JSONOptions{}
	if configured, ok := w.(*jsonWriter); ok {
		options, w = configured.options, configured.Writer
	}
	var err error
	if v, err = Project(v, options.Fields); err != nil {
		return err
	}
	encoder := json.NewEncoder(w)
	if !options.Compact {
		encoder.SetIndent("", "  ")
	}
	return encoder.Encode(v)
}
