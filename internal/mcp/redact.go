package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
)

// serialKey is the API's field for the inverter's serial number.
const serialKey = "sn"

// withoutSerial removes the serial number from an API answer: an
// assistant's provider sees every tool result, and no tool needs it. An
// answer that does not mention it is returned as it came.
func withoutSerial(body string) string {
	if !strings.Contains(body, `"`+serialKey+`"`) {
		return body
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber() // numbers stay as the API wrote them
	var v any
	if err := dec.Decode(&v); err != nil {
		return body // an error text, not an API object
	}
	dropKey(v, serialKey)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "{}"
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// dropKey deletes key at every depth.
func dropKey(v any, key string) {
	switch x := v.(type) {
	case map[string]any:
		delete(x, key)
		for _, e := range x {
			dropKey(e, key)
		}
	case []any:
		for _, e := range x {
			dropKey(e, key)
		}
	}
}
