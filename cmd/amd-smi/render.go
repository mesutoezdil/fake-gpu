package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// obj is a JSON object that keeps its order.
type (
	pair struct {
		key string
		val any
	}
	obj []pair
)

func (o obj) get(key string) (any, bool) {
	i := slices.IndexFunc(o, func(p pair) bool { return p.key == key })
	if i < 0 {
		return nil, false
	}
	return o[i].val, true
}

func (o obj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	for i, p := range o {
		b.WriteByte("{,"[min(i, 1)])
		k, err := compact(p.key)
		if err != nil {
			return nil, err
		}
		v, err := compact(p.val)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	if len(o) == 0 {
		b.WriteByte('{')
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// compact is json.Marshal that leaves <, > and & alone, as Python does.
func compact(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return bytes.TrimSpace(b.Bytes()), err
}

// quantity is a value with its unit.
type quantity struct {
	val  any
	unit string
}

func (q quantity) MarshalJSON() ([]byte, error) {
	return obj{{"value", q.val}, {"unit", q.unit}}.MarshalJSON()
}

func (q quantity) String() string {
	switch {
	case q.val == na:
		return na
	case q.unit == "C":
		return fmt.Sprintf("%v °C", q.val)
	}
	return fmt.Sprintf("%v %s", q.val, q.unit)
}

// in gives a value its unit. N/A has none.
func in(v any, unit string) any {
	if v == na {
		return na
	}
	return quantity{v, unit}
}

// page is what a command prints: a record per GPU, and where a format is not
// simply those, that format.
type page struct {
	rows   []obj
	json   any
	tables [][]obj // CSV
	text   string
}

func render(out io.Writer, format string, p page) error {
	switch {
	case format == "json":
		e := json.NewEncoder(out)
		e.SetEscapeHTML(false)
		e.SetIndent("", "    ")
		if p.json == nil {
			p.json = p.rows
		}
		return e.Encode(p.json)
	case format == "csv":
		if p.tables == nil {
			p.tables = [][]obj{p.rows}
		}
		for i, t := range p.tables {
			if i > 0 {
				fmt.Fprintln(out)
			}
			if err := writeCSV(out, t); err != nil {
				return err
			}
		}
		return nil
	case p.text == "":
		var b strings.Builder
		for _, row := range p.rows {
			for _, f := range row {
				if f.key == "gpu" || f.key == "timestamp" {
					human(&b, 0, obj{f})
				} else {
					human(&b, 1, obj{f})
				}
			}
			b.WriteByte('\n')
		}
		p.text = b.String()
	}
	_, err := io.WriteString(out, p.text)
	return err
}

func human(b *strings.Builder, depth int, o obj) {
	pad := strings.Repeat("    ", depth)
	for _, p := range o {
		key := pad + strings.ToUpper(p.key) + ":"
		if p.key == "clock" {
			p.val = knownClocks(p.val)
		}
		switch v := p.val.(type) {
		case obj:
			b.WriteString(key + "\n")
			human(b, depth+1, v)
		case []any:
			b.WriteString(key + "\n")
			for _, e := range v {
				if e, ok := e.(obj); ok {
					human(b, depth+1, e)
				} else {
					fmt.Fprintf(b, "%s    - %v\n", pad, e)
				}
			}
		default:
			fmt.Fprintf(b, "%s %v\n", key, v)
		}
	}
}

// knownClocks drops the N/A values, which the real tool leaves out of text.
func knownClocks(v any) any {
	clocks, ok := v.(obj)
	if !ok {
		return v
	}
	var out obj
	for _, c := range clocks {
		if fields, ok := c.val.(obj); ok {
			fields = slices.DeleteFunc(slices.Clone(fields), func(p pair) bool { return p.val == na })
			if len(fields) == 0 {
				continue
			}
			c.val = fields
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return na
	}
	return out
}

// flatten makes one level of a record. Children of a section get its key in
// front of theirs only one level further down, as in the real tool.
func flatten(o obj) obj {
	var out obj
	for _, p := range o {
		section, ok := p.val.(obj)
		if !ok {
			out = append(out, p)
			continue
		}
		if len(section) > 1 {
			var flat obj
			for _, s := range section {
				child, ok := s.val.(obj)
				if !ok {
					flat = append(flat, s)
				}
				for _, c := range child {
					flat = append(flat, pair{s.key + "_" + c.key, c.val})
				}
			}
			section = flat
		}
		out = append(out, flatten(section)...)
	}
	return out
}

func writeCSV(out io.Writer, rows []obj) error {
	w := csv.NewWriter(out)
	w.UseCRLF = true
	var header []string
	flat := make([]obj, len(rows))
	for i, r := range rows {
		flat[i] = flatten(r)
		for _, p := range flat[i] {
			if !slices.Contains(header, p.key) {
				header = append(header, p.key)
			}
		}
	}
	lines := [][]string{header}
	for _, r := range flat {
		line := make([]string, len(header))
		for i, key := range header {
			line[i] = na
			if v, ok := r.get(key); ok {
				line[i] = plain(v)
			}
		}
		lines = append(lines, line)
	}
	return w.WriteAll(lines)
}

// plain is a CSV cell: no units, and lists the way Python prints them.
func plain(v any) string {
	switch v := v.(type) {
	case quantity:
		return fmt.Sprint(v.val)
	case []any, obj:
		return python(v)
	}
	return fmt.Sprint(v)
}

func python(v any) string {
	var parts []string
	switch v := v.(type) {
	case string:
		return "'" + v + "'"
	case []any:
		for _, e := range v {
			parts = append(parts, python(e))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case obj:
		for _, p := range v {
			parts = append(parts, python(p.key)+": "+python(p.val))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case quantity:
		return python(obj{{"value", v.val}, {"unit", v.unit}})
	}
	return fmt.Sprint(v)
}
