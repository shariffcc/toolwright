package output

import (
	"encoding/json"
	"errors"
	"io"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// Envelope is the JSON shape every command prints with --json (PLAN.md §4).
// The `json:"..."` struct tags tell encoding/json which key name to use.
type Envelope struct {
	Tool     string    `json:"tool"`
	Version  string    `json:"version"`
	OK       bool      `json:"ok"`
	Data     any       `json:"data"`
	Warnings []string  `json:"warnings"`
	Error    *ErrorObj `json:"error"` // pointer so "no error" encodes as null
}

// ErrorObj is the envelope's error object.
type ErrorObj struct {
	Code    apperr.Code `json:"code"`
	Message string      `json:"message"`
}

// NewEnvelope builds an envelope. A non-nil err sets ok=false and fills the
// error object; data is still included (e.g. ssl results with a failed check).
func NewEnvelope(tool, version string, data any, warnings []string, err error) Envelope {
	if warnings == nil {
		warnings = []string{} // encode as [] rather than null: easier for jq users
	}
	env := Envelope{Tool: tool, Version: version, OK: err == nil, Data: data, Warnings: warnings}
	if err != nil {
		env.Error = &ErrorObj{Code: apperr.CodeOf(err), Message: errorMessage(err)}
	}
	return env
}

// errorMessage prefers the human message of an *apperr.Error.
func errorMessage(err error) string {
	var ae *apperr.Error
	if errors.As(err, &ae) && ae.Message != "" && ae.Err == nil {
		return ae.Message
	}
	return err.Error()
}

// WriteJSON encodes v as indented JSON followed by a newline.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false) // keep "<" and "&" readable in paths/commands
	return enc.Encode(v)
}
