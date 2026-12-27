// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package vault

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/compose-spec/compose-go/v2/template"
)

// DotenvFile is the file of the project directory the env backend reads a variable from when the environment does not
// have it, as Docker Compose does.
const DotenvFile = ".env"

func readEnvBackend(_ Settings, name, dir string, _ bool) (string, error) {
	return readEnvSecret(name, dir)
}

func readEnvSecret(name, dir string) (string, error) {
	if value, ok := os.LookupEnv(name); ok {
		if value != "" {
			return value, nil
		}
		if vars, err := readDotenv(dir); err == nil && vars[name] != "" {
			message := fmt.Sprintf("environment variable %s is not set: it is empty, which hides the one in %s", name, DotenvFile)
			return "", &Error{State: StateMissing, Reason: fmt.Sprintf("it is empty, which hides the one in %s", DotenvFile), Message: message, Err: ErrNotFound}
		}
		message := fmt.Sprintf("environment variable %s is not set", name)
		return "", &Error{State: StateMissing, Message: message, Err: ErrNotFound}
	}
	vars, err := readDotenv(dir)
	if err != nil {
		return "", &Error{State: StateUnreadable, Reason: err.Error(), Message: err.Error(), Err: err}
	}
	value, ok := vars[name]
	if !ok {
		message := fmt.Sprintf("environment variable %s is not set", name)
		return "", &Error{State: StateMissing, Message: message, Err: ErrNotFound}
	}
	if value == "" {
		message := fmt.Sprintf("%s: %s is empty in %s", ErrEmpty, name, DotenvFile)
		return "", &Error{State: StateEmpty, Message: message, Err: ErrEmpty}
	}
	return value, nil
}

// FromDotenv tells whether the env backend reads name from the project's .env rather than the environment.
func FromDotenv(backend, name, dir string) bool {
	if backend != EnvBackend {
		return false
	}
	if _, ok := os.LookupEnv(name); ok {
		return false
	}
	vars, err := readDotenv(dir)
	_, ok := vars[name]
	return err == nil && ok
}

// DotenvError is a .env that cannot be parsed. It never holds a value: the parser's own messages can quote one.
type DotenvError struct {
	Line   int    // 0 when the parser does not say
	Reason string // a message of egzo's, or empty
}

func (e *DotenvError) Error() string {
	message := DotenvFile + " cannot be read"
	if e.Line > 0 {
		message = fmt.Sprintf("%s: line %d is not valid", DotenvFile, e.Line)
	}
	if e.Reason != "" {
		message += ": " + e.Reason
	}
	return message
}

var dotenvLine = regexp.MustCompile(`^line (\d+):`)

// ReadDotenv reads the variables of the project's .env (none when there is no file). An error never holds a value.
func ReadDotenv(dir string) (map[string]string, error) { return readDotenv(dir) }

// readDotenv parses the project's .env with Compose's own parser, ${VAR} taken from the environment first, then
// from the lines above. No file, or a directory by that name, is no variable.
func readDotenv(dir string) (map[string]string, error) {
	path := filepath.Join(dir, DotenvFile)
	if info, err := os.Stat(path); errors.Is(err, os.ErrNotExist) || err == nil && info.IsDir() {
		return nil, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }() // read only
	vars, err := dotenv.ParseWithLookup(file, os.LookupEnv)
	if err == nil {
		return vars, nil
	}
	problem := &DotenvError{}
	var missing *template.MissingRequiredError
	var invalid *template.InvalidTemplateError
	switch {
	case errors.As(err, &missing):
		problem.Reason = "required variable " + missing.Variable + " is missing a value"
	case errors.As(err, &invalid):
		problem.Reason = "a ${...} in a value is not valid"
	default:
		if m := dotenvLine.FindStringSubmatch(err.Error()); m != nil {
			problem.Line, _ = strconv.Atoi(m[1])
		}
	}
	return nil, problem
}
