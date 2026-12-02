package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

type inputError struct{ message string }

func (e *inputError) Error() string { return e.message }

func invalidInput(field, reason string) error {
	return &inputError{message: fmt.Sprintf("Invalid input for %s: %s", field, reason)}
}

type arguments map[string]json.RawMessage

func parseArguments(raw json.RawMessage) (arguments, error) {
	if len(raw) == 0 {
		return arguments{}, nil
	}
	if unpairedSurrogates(raw) != 0 {
		return nil, invalidInput("arguments", "strings must be valid Unicode")
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, invalidInput("arguments", "must be an object")
	}
	var args arguments
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidInput("arguments", "must be an object")
	}
	return args, nil
}

func (args arguments) text(name string, required, nonblank bool, max int) (string, error) {
	raw, present := args[name]
	if !present {
		if required {
			return "", invalidInput(name, "is required")
		}
		return "", nil
	}
	raw = bytes.TrimSpace(raw)
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", invalidInput(name, "must be a string")
	}
	if strings.ContainsRune(value, 0) || utf16Length(value) > max {
		return "", invalidInput(name, fmt.Sprintf("must contain no NUL and at most %d UTF-16 units", max))
	}
	if nonblank && strings.TrimFunc(value, ecmaWhitespace) == "" {
		return "", invalidInput(name, "must not be blank")
	}
	return value, nil
}

func utf16Length(value string) int {
	n := 0
	for _, r := range value {
		n += utf16.RuneLen(r)
	}
	return n
}

func ecmaWhitespace(r rune) bool {
	return (r >= '\t' && r <= '\r') || r == ' ' || r == '\u00a0' || r == '\u1680' ||
		(r >= '\u2000' && r <= '\u200a') || r == '\u2028' || r == '\u2029' ||
		r == '\u202f' || r == '\u205f' || r == '\u3000' || r == '\ufeff'
}

var uuidV7 = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func (args arguments) id(name string, required bool) (string, error) {
	value, err := args.text(name, required, false, 36)
	if err != nil {
		return "", err
	}
	if _, present := args[name]; present && !uuidV7.MatchString(value) {
		return "", invalidInput(name, "must be a UUIDv7")
	}
	return strings.ToLower(value), nil
}

func (args arguments) integer(name string, defaultValue, min, max int) (int, error) {
	raw, present := args[name]
	if !present {
		return defaultValue, nil
	}
	value, err := strconv.ParseFloat(string(bytes.TrimSpace(raw)), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value ||
		value < float64(min) || value > float64(max) {
		return 0, invalidInput(name, fmt.Sprintf("must be an integer from %d to %d", min, max))
	}
	return int(value), nil
}

func (args arguments) limit() (int, error) {
	return args.integer("limit", 20, 1, 50)
}
