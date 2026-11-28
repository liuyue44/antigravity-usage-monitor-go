// Package jsonx reads the loose JSON objects exchanged with the existing JS and host APIs.
package jsonx

import (
	"encoding/json"
	"math"
	"strconv"
	"time"
)

type Object = map[string]any

func Obj(v any) Object { x, _ := v.(Object); return x }
func Arr(v any) []any { x, _ := v.([]any); return x }
func Str(v any) string { x, _ := v.(string); return x }
func Bool(v any) bool { x, _ := v.(bool); return x }

func Number(v any) (float64, bool) {
	var n float64
	var err error
	switch x := v.(type) {
	case float64: n = x
	case int: n = float64(x)
	case int64: n = float64(x)
	case json.Number: n, err = x.Float64()
	case string: n, err = strconv.ParseFloat(x, 64)
	default: return 0, false
	}
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}

func Num(v any) float64 { n, _ := Number(v); return n }
func Int(v any) int64 { return int64(Num(v)) }

func First(values ...any) string {
	for _, v := range values {
		if s := Str(v); s != "" { return s }
	}
	return ""
}

func ISO(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func Millis(v any) int64 {
	if t, err := time.Parse(time.RFC3339Nano, Str(v)); err == nil { return t.UnixMilli() }
	return Int(v)
}
