package seedfile

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// csvRows reads rows: !csv <file>: a header naming the columns (and key, tenant), then one row
// per record. Cells are text Postgres casts to each column's type; an empty cell is NULL.
func (l *loader) csvRows(at pos, x node) []rowItem {
	rel, _ := x.scalar()
	p, data, err := x.d.src.read(at, x.d.path, strings.TrimSpace(rel))
	if err != nil {
		l.ps.addErr(err)
		return nil
	}
	file := x.d.src.name(p)
	rd := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(data, []byte("\ufeff"))))
	header, err := rd.Read()
	if err != nil {
		l.ps.add(csvProblem(file, err))
		return nil
	}
	for i, h := range header {
		header[i] = strings.TrimSpace(h)
		if header[i] == "" || slices.Contains(header[:i], header[i]) {
			l.ps.add(pos{file: file, line: 1, col: 1}, "header column %d is empty or repeated", i+1)
			return nil
		}
	}
	var out []rowItem
	for {
		rec, err := rd.Read()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			l.ps.add(csvProblem(file, err))
			return out
		}
		line, _ := rd.FieldPos(0)
		item := rowItem{at: pos{file: file, line: line, col: 1}, fields: make([]field, len(rec))}
		for i, v := range rec {
			lit := jsonNull
			if v != "" {
				lit = stringLit(v)
			}
			item.fields[i] = field{name: header[i], value: lit, text: v}
		}
		out = append(out, item)
	}
}

// csvProblem returns where a CSV file's error is and what it says: a *csv.ParseError at its line
// and column; any other error (an empty file's io.EOF) at the start.
func csvProblem(file string, err error) (pos, string, error) {
	at, msg := pos{file: file, line: 1, col: 1}, err
	var pe *csv.ParseError
	if errors.As(err, &pe) {
		at.line, at.col, msg = pe.Line, pe.Column, pe.Err
	}
	if errors.Is(err, io.EOF) {
		msg = errors.New("the file has no header")
	}
	return at, "%v", msg
}

// jsonRows reads rows: !json <file>: an array of objects, one row each, whose members are
// the columns (and key, tenant) with their JSON values.
func (l *loader) jsonRows(at pos, x node) []rowItem {
	rel, _ := x.scalar()
	p, data, err := x.d.src.read(at, x.d.path, strings.TrimSpace(rel))
	if err != nil {
		l.ps.addErr(err)
		return nil
	}
	file := x.d.src.name(p)
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		l.ps.add(pos{file: file, line: 1, col: 1}, "the file must be a JSON array of objects, one per row")
		return nil
	}
	var out []rowItem
	for dec.More() {
		off := dec.InputOffset()
		for off < int64(len(data)) && strings.ContainsRune(" \t\r\n,", rune(data[off])) {
			off++
		}
		item := rowItem{at: pos{file: file, line: lineAt(data, off), col: 1}}
		fields, err := jsonObject(dec)
		if err != nil {
			l.ps.add(item.at, "%v", err)
			return out
		}
		item.fields = fields
		out = append(out, item)
	}
	end := pos{file: file, line: lineAt(data, dec.InputOffset()), col: 1}
	if _, err := dec.Token(); err != nil {
		l.ps.add(end, "the array does not end: %v", err)
	} else if dec.More() {
		l.ps.add(end, "the file holds more than the array")
	}
	return out
}

// jsonObject reads the next value of dec, which must be an object, as fields in the order the
// file gives them; a name given twice is two fields, which the row refuses.
func jsonObject(dec *json.Decoder) ([]field, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok != json.Delim('{') {
		return nil, fmt.Errorf("a row must be a JSON object, not %s", jsonKind(tok))
	}
	var out []field
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		name, _ := key.(string)
		out = append(out, field{name: name, value: litExpr(v), text: jsonText(v)})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return out, nil
}

// jsonKind names the kind of JSON value tok starts.
func jsonKind(tok json.Token) string {
	switch tok.(type) {
	case json.Delim:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "bool"
	}
	return "null"
}

// lineAt returns the line of data's byte offset off, from 1.
func lineAt(data []byte, off int64) int {
	off = min(max(off, 0), int64(len(data)))
	return 1 + bytes.Count(data[:off], []byte("\n"))
}
