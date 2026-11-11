package yeelight

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/rotisserie/eris"
)

// command is a COMMAND message (spec §4.1).
type command struct {
	ID     int    `json:"id"`
	Method string `json:"method"`
	Params []any  `json:"params"`
}

// encode returns the wire form: one JSON object terminated by CRLF.
func (c command) encode() ([]byte, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, eris.Wrapf(err, "marshal %s command", c.Method)
	}
	return append(b, lineEnding...), nil
}

type commandError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *commandError) Error() string {
	return fmt.Sprintf("%s (%d)", e.Message, e.Code)
}

// message is any line received on the control connection: either a RESULT
// (id + result/error, spec §4.2) or a NOTIFICATION (method + params, §4.3).
type message struct {
	ID     *int           `json:"id"`
	Result []any          `json:"result"`
	Error  *commandError  `json:"error"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

type commandResult struct {
	values []string
	err    error
}

// propString converts a property value to its string form. The spec says
// values are strings, but numbers are accepted too in case firmware differs.
func propString(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}
