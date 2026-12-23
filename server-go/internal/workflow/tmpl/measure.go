package tmpl

import (
	"errors"
	"math"
	"reflect"
	"time"
)

var (
	errFunction = errors.New("a function cannot be used as a value")
	errNumber   = errors.New("the result is not a number that can be stored")
	errDate     = errors.New("the date is outside the years 0 to 9999")
)

const (
	quoteBytes   = 2
	numberBytes  = 8 // an estimate: enough to bound a long list of them
	maxValueDeep = 64
)

// measure estimates the size of v as JSON and stops as soon as it is over the
// bound of one value, before anything is built from it. It refuses functions,
// which print as addresses in the process.
func measure(v any) (int, error) {
	m := &meter{}
	err := m.add(v, 0)
	return m.size, err
}

type meter struct{ size int }

func (m *meter) count(n int) error {
	if m.size += n; m.size > maxValueBytes+quoteBytes {
		return ErrTooLarge
	}
	return nil
}

func (m *meter) add(v any, depth int) error {
	if depth > maxValueDeep {
		return ErrTooLarge
	}
	switch val := v.(type) {
	case nil, bool, int, int64, time.Duration, *time.Location:
		return m.count(numberBytes)
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return errNumber
		}
		return m.count(numberBytes)
	case time.Time:
		if year := val.Year(); year < 0 || year > 9999 {
			return errDate
		}
		return m.count(numberBytes)
	case string:
		return m.count(encodedLen(val))
	case []any:
		return m.list(val, depth)
	case map[string]any:
		return m.object(val, depth)
	}
	return m.reflected(reflect.ValueOf(v), depth)
}

func (m *meter) list(items []any, depth int) error {
	for _, item := range items {
		if err := m.element(item, depth); err != nil {
			return err
		}
	}
	return nil
}

func (m *meter) object(fields map[string]any, depth int) error {
	for key, item := range fields {
		if err := m.count(encodedLen(key)); err != nil {
			return err
		}
		if err := m.element(item, depth); err != nil {
			return err
		}
	}
	return nil
}

// element is one item of a list or map, with its separator.
func (m *meter) element(v any, depth int) error {
	if err := m.count(1); err != nil {
		return err
	}
	return m.add(v, depth+1)
}

// reflected covers the typed lists and maps the library returns.
func (m *meter) reflected(v reflect.Value, depth int) error {
	switch v.Kind() {
	case reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return errFunction
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if err := m.element(v.Index(i).Interface(), depth); err != nil {
				return err
			}
		}
		return nil
	case reflect.Map:
		return m.typedMap(v, depth)
	}
	return m.count(numberBytes)
}

func (m *meter) typedMap(v reflect.Value, depth int) error {
	for entries := v.MapRange(); entries.Next(); {
		if err := m.element(entries.Key().Interface(), depth); err != nil {
			return err
		}
		if err := m.element(entries.Value().Interface(), depth); err != nil {
			return err
		}
	}
	return nil
}

// encodedLen is the length of s as a JSON string.
func encodedLen(s string) int {
	n := len(s) + quoteBytes
	for i := range len(s) {
		switch c := s[i]; {
		case c == '"' || c == '\\' || c == '\n' || c == '\r' || c == '\t':
			n++
		case c < 0x20 || c == '<' || c == '>' || c == '&':
			n += 5
		}
	}
	return n
}
