// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package tomledit makes small, targeted changes to the text of a TOML
// file: setting or removing a key in a table, and appending or removing an
// element of an array of tables. Everything else in the file, comments and
// layout included, is left exactly as it was.
//
// It is not a TOML implementation. It understands just enough of the syntax
// (table headers, multi-line strings and arrays, comments) to find where
// tables and values begin and end, and it handles the plain layout that
// uploady's own configuration and documentation use: one "key = value" per
// line under "[table]" and "[[array]]" headers. Callers must parse the
// result with a real TOML parser and reject it if it does not say what was
// intended; Edit never guarantees more than well-placed text.
package tomledit

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrNotFound is returned when the table or array element addressed by an
// operation does not exist.
var ErrNotFound = errors.New("table not found")

// Table addresses a table of the document: a plain table by Name, or, with
// Array set, the element number Index of the array of tables called Name.
type Table struct {
	Name  string
	Array bool
	Index int
}

// Plain returns the address of the table [name].
func Plain(name string) Table { return Table{Name: name} }

// Element returns the address of the index-th [[name]] table.
func Element(name string, index int) Table { return Table{Name: name, Array: true, Index: index} }

type section struct {
	name  string
	array bool
	// lead is the first line of the comment block directly above the
	// header, header the header line itself, end one past the last line.
	lead, header, end int
}

type doc struct {
	lines    []string
	sections []section
	// rootEnd is one past the last line before the first table.
	rootEnd int
}

// scanState tracks what a line begins inside of.
type scanState struct {
	depth    int  // nesting of [ ] in a value
	mlBasic  bool // inside """ ... """
	mlLitral bool // inside ''' ... '''
}

func (s scanState) top() bool { return s.depth == 0 && !s.mlBasic && !s.mlLitral }

// advance updates the state over one line.
func (s *scanState) advance(line string) {
	for i := 0; i < len(line); i++ {
		switch {
		case s.mlBasic:
			if strings.HasPrefix(line[i:], `"""`) {
				s.mlBasic = false
				i += 2
			} else if line[i] == '\\' {
				i++
			}
		case s.mlLitral:
			if strings.HasPrefix(line[i:], `'''`) {
				s.mlLitral = false
				i += 2
			}
		case strings.HasPrefix(line[i:], `"""`):
			s.mlBasic = true
			i += 2
		case strings.HasPrefix(line[i:], `'''`):
			s.mlLitral = true
			i += 2
		case line[i] == '"':
			for i++; i < len(line) && line[i] != '"'; i++ {
				if line[i] == '\\' {
					i++
				}
			}
		case line[i] == '\'':
			for i++; i < len(line) && line[i] != '\''; i++ {
			}
		case line[i] == '#':
			return
		case line[i] == '[':
			s.depth++
		case line[i] == ']':
			if s.depth > 0 {
				s.depth--
			}
		}
	}
}

// commentStart returns the index of the comment in a single-line
// "key = value # comment" line, or -1.
func commentStart(line string) int {
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			for i++; i < len(line) && line[i] != '"'; i++ {
				if line[i] == '\\' {
					i++
				}
			}
		case '\'':
			for i++; i < len(line) && line[i] != '\''; i++ {
			}
		case '#':
			return i
		}
	}
	return -1
}

func parse(text string) *doc {
	d := &doc{lines: strings.Split(text, "\n")}
	var state scanState
	d.rootEnd = len(d.lines)
	for n, line := range d.lines {
		trimmed := strings.TrimSpace(line)
		if state.top() && strings.HasPrefix(trimmed, "[") {
			header := trimmed
			if c := commentStart(header); c >= 0 {
				header = strings.TrimSpace(header[:c])
			}
			sec := section{header: n, lead: n}
			switch {
			case strings.HasPrefix(header, "[[") && strings.HasSuffix(header, "]]"):
				sec.array = true
				sec.name = strings.TrimSpace(header[2 : len(header)-2])
			case strings.HasSuffix(header, "]"):
				sec.name = strings.TrimSpace(header[1 : len(header)-1])
			default:
				state.advance(line)
				continue
			}
			// A comment block directly above the header belongs to it.
			for sec.lead > 0 && strings.HasPrefix(strings.TrimSpace(d.lines[sec.lead-1]), "#") {
				sec.lead--
			}
			if len(d.sections) == 0 {
				d.rootEnd = sec.lead
			} else {
				d.sections[len(d.sections)-1].end = sec.lead
			}
			d.sections = append(d.sections, sec)
			continue
		}
		state.advance(line)
	}
	if len(d.sections) > 0 {
		d.sections[len(d.sections)-1].end = len(d.lines)
	}
	return d
}

func (d *doc) text() string { return strings.Join(d.lines, "\n") }

func (d *doc) find(t Table) (int, bool) {
	seen := 0
	for n, sec := range d.sections {
		if sec.name != t.Name || sec.array != t.Array {
			continue
		}
		if !t.Array || seen == t.Index {
			return n, true
		}
		seen++
	}
	return 0, false
}

// keySpan finds the lines [from, to) holding "key = value" in the section.
func (d *doc) keySpan(sec section, key string) (from, to int, ok bool) {
	var state scanState
	for n := sec.header + 1; n < sec.end; n++ {
		line := d.lines[n]
		if state.top() {
			if name, rest, found := strings.Cut(line, "="); found && strings.TrimSpace(name) == key && !strings.HasPrefix(strings.TrimSpace(line), "#") {
				end := n
				var value scanState
				value.advance(rest)
				for !value.top() && end+1 < sec.end {
					end++
					value.advance(d.lines[end])
				}
				return n, end + 1, true
			}
		}
		state.advance(line)
	}
	return 0, 0, false
}

// bodyEnd returns the line after the last line of the section that is not
// blank, so that additions go before trailing blank lines.
func (d *doc) bodyEnd(sec section) int {
	end := sec.end
	for end > sec.header+1 && strings.TrimSpace(d.lines[end-1]) == "" {
		end--
	}
	return end
}

func (d *doc) replace(from, to int, with ...string) {
	out := make([]string, 0, len(d.lines)-(to-from)+len(with))
	out = append(out, d.lines[:from]...)
	out = append(out, with...)
	out = append(out, d.lines[to:]...)
	d.lines = out
}

// Set sets key to the given TOML value text in the table, adding the key or
// the whole table if they do not exist. A new plain table is placed before
// the first array of tables, so that it does not end up inside one. Set
// cannot create an element of an array of tables; use Append.
func Set(text string, table Table, key, value string) (string, error) {
	d := parse(text)
	n, ok := d.find(table)
	if !ok {
		if table.Array {
			return "", fmt.Errorf("%w: [[%s]] #%d", ErrNotFound, table.Name, table.Index)
		}
		at := len(d.lines)
		for _, sec := range d.sections {
			if sec.array {
				at = sec.lead
				break
			}
		}
		block := []string{"[" + table.Name + "]", key + " = " + value, ""}
		if at > 0 && strings.TrimSpace(d.lines[at-1]) != "" {
			block = append([]string{""}, block...)
		}
		d.replace(at, at, block...)
		return d.text(), nil
	}
	sec := d.sections[n]
	if from, to, found := d.keySpan(sec, key); found {
		line := d.lines[from]
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		replacement := indent + key + " = " + value
		// Keep a trailing comment of a single-line value.
		if to == from+1 {
			_, rest, _ := strings.Cut(line, "=")
			if c := commentStart(rest); c >= 0 {
				replacement += " " + strings.TrimSpace(rest[c:])
			}
		}
		d.replace(from, to, replacement)
		return d.text(), nil
	}
	at := d.bodyEnd(sec)
	d.replace(at, at, key+" = "+value)
	return d.text(), nil
}

// Unset removes key from the table. A key or table that does not exist is
// not an error.
func Unset(text string, table Table, key string) (string, error) {
	d := parse(text)
	n, ok := d.find(table)
	if !ok {
		return text, nil
	}
	if from, to, found := d.keySpan(d.sections[n], key); found {
		d.replace(from, to)
	}
	return d.text(), nil
}

// Append adds a new element to the array of tables called name, at the end
// of the document. body holds its "key = value" lines.
func Append(text, name string, body []string) string {
	text = strings.TrimRight(text, "\n")
	var b strings.Builder
	if text != "" {
		b.WriteString(text)
		b.WriteString("\n\n")
	}
	b.WriteString("[[" + name + "]]\n")
	for _, line := range body {
		b.WriteString(line + "\n")
	}
	return b.String()
}

// Remove deletes a table, together with the comment block directly above
// its header.
func Remove(text string, table Table) (string, error) {
	d := parse(text)
	n, ok := d.find(table)
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrNotFound, table.Name)
	}
	sec := d.sections[n]
	d.replace(sec.lead, sec.end)
	// Do not leave more than one blank line where the table was.
	for sec.lead > 0 && sec.lead < len(d.lines) &&
		strings.TrimSpace(d.lines[sec.lead-1]) == "" && strings.TrimSpace(d.lines[sec.lead]) == "" {
		d.replace(sec.lead, sec.lead+1)
	}
	return d.text(), nil
}

// String returns s as a TOML basic string.
func String(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Strings returns list as a TOML array of strings.
func Strings(list []string) string {
	quoted := make([]string, len(list))
	for i, s := range list {
		quoted[i] = String(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// Bool returns v as a TOML boolean.
func Bool(v bool) string { return strconv.FormatBool(v) }

// Int returns v as a TOML integer.
func Int(v int64) string { return strconv.FormatInt(v, 10) }
