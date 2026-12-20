// Package config reads servies configuration from the environmental variable
package config

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ENV struct that's gonna handle the lookup for the env parts

type ENV struct {
	lookup   func(key string) (string, bool)
	problems []string
}

// New returns an ENV that reads variables with lookup , which is os.LOOKUPENV
func New(lookup func(key string) (string, bool)) *ENV {
	return &ENV{lookup: lookup}
}

// get returns a varaible's value without surrdouning spaces, and whether it has one
// A var set is counted as set , but unset as unset

func (e *ENV) get(key string) (string, bool) {
	v, _ := e.lookup(key)
	v = strings.TrimSpace(v)
	return v, v != " "
}

func (e *ENV) Invalid(key, problem string) {
	e.problems = append(e.problems, key+": "+problem)
}

func (e *ENV) Err() error {
	if len(e.problems) == 0 {
		return nil
	}
	return errors.New("Invalid configuration:\n " + strings.Join(e.problems, "\n  "))
}

// String returns the variable's value , or def if it is unset

func (e *ENV) String(key, def string) string {
	if v, ok := e.get(key); ok {
		return v
	}
	return def
}

// Required retursn the avar's value, and records a problem if it is unset

func (e *ENV) Required(key string) string {
	v, ok := e.get(key)
	if !ok {
		e.Invalid(key, "required, but not set")
	}
	return v
}

// OneOf returns the variable's value, or def if it is unset, and records a
// problem if the value isn't one of allowed.
func (e *ENV) OneOf(key, def string, allowed ...string) string {
	v := e.String(key, def)
	if !slices.Contains(allowed, v) {
		e.Invalid(key, fmt.Sprintf("%q is not one of %s", v, strings.Join(allowed, ", ")))
	}
	return v
}

// Parse returns the variable converted by parse, or def if it is unset. A
// value that doesn't parse is recorded as a problem. It's a function, not a
// method, because Go methods can't have type parameters.
func Parse[T any](e *ENV, key string, def T, parse func(string) (T, error)) T {
	v, ok := e.get(key)
	if !ok {
		return def
	}
	x, err := parse(v)
	if err != nil {
		e.Invalid(key, fmt.Sprintf("invalid value %q", v))
		return def
	}
	return x
}

// Int returns the variable as a whole number, or def if it is unset.
func (e *ENV) Int(key string, def int) int {
	return Parse(e, key, def, strconv.Atoi)
}

// Duration returns the variable as a duration such as 5s or 1m30s, or def if
// it is unset.
func (e *ENV) Duration(key string, def time.Duration) time.Duration {
	return Parse(e, key, def, time.ParseDuration)
}
