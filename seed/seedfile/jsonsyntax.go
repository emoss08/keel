package seedfile

import (
	"bytes"
	"encoding/json"
	"errors"
)

// jsonInvalid reports where data stops being one JSON value, as a line and a column, or
// invalid false when data is one. Checking before decoding keeps the standard library's wording,
// which changes between Go releases, out of every message.
func jsonInvalid(data []byte) (line, col int, invalid bool) {
	if json.Valid(data) {
		return 0, 0, false
	}
	off := int64(len(data))
	if se, ok := errors.AsType[*json.SyntaxError](json.Unmarshal(data, new(json.RawMessage))); ok {
		off = se.Offset
	}
	return lineAt(data, off), colAt(data, off), true
}

// colAt is the 1-based column of the byte before offset off of data (the byte a decoder stopped
// at), counted in bytes from the start of its line.
func colAt(data []byte, off int64) int {
	off = min(max(off, 1), int64(len(data)))
	return int(off) - (bytes.LastIndexByte(data[:off-1], '\n') + 1)
}
