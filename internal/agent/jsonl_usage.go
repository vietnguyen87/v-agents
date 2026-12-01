package agent

import (
	"bufio"
	"encoding/json"
	"os"
)

// ScanJSONLines calls fn for every line of path that parses as a JSON object.
// Non-JSON lines (terminal noise) are skipped.
func ScanJSONLines(path string, fn func(map[string]any)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		start := 0
		for start < len(line) && line[start] != '{' {
			start++
		}
		if start == len(line) {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(line[start:], &obj) == nil {
			fn(obj)
		}
	}
	return sc.Err()
}

// Num reads a numeric JSON field as int64.
func Num(m map[string]any, key string) int64 {
	if v, ok := m[key].(float64); ok {
		return int64(v)
	}
	return 0
}

// Obj reads a nested JSON object.
func Obj(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

// Str reads a string JSON field.
func Str(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}
