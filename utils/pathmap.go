package utils

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PathMapping relocates only an explicitly declared legacy root. Targets are
// relative to the mapping file, so the mapping and copied data can move together.
type PathMapping struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type PathMap struct {
	Schema int           `json:"schema"`
	Roots  []PathMapping `json:"roots"`
	base   string
}

func AbsolutePath(value string) bool {
	return filepath.IsAbs(value) || filepath.VolumeName(value) != "" ||
		(len(value) > 1 && value[1] == ':') || strings.HasPrefix(value, "/") || strings.HasPrefix(value, "\\\\")
}

func LoadPathMap(path string) (*PathMap, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var mapping PathMap
	if err := json.Unmarshal(data, &mapping); err != nil {
		return nil, err
	}
	if mapping.Schema != 1 {
		return nil, fmt.Errorf("unsupported path map schema")
	}
	mapping.base, err = filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, root := range mapping.Roots {
		if !AbsolutePath(root.From) || root.To == "" || AbsolutePath(root.To) || strings.Contains(root.To, "\\") {
			return nil, fmt.Errorf("path map requires a legacy root and a map-relative target")
		}
		key := pathWire(root.From)
		if len(key) > 1 && key[1] == ':' {
			key = strings.ToLower(key)
		}
		if seen[key] {
			return nil, fmt.Errorf("duplicate legacy root in path map")
		}
		seen[key] = true
	}
	return &mapping, nil
}

func pathWire(path string) string { return strings.TrimRight(strings.ReplaceAll(path, "\\", "/"), "/") }

// Resolve leaves an unmapped value untouched. Callers still validate the
// resolved file against the selected dataset; no basename fallback is allowed.
func (m *PathMap) Resolve(value string) (string, error) {
	if m == nil {
		return value, nil
	}
	wire := pathWire(value)
	best := -1
	var selected *PathMapping
	for i := range m.Roots {
		root := &m.Roots[i]
		prefix := pathWire(root.From)
		match, candidate := wire, prefix
		if len(prefix) > 1 && prefix[1] == ':' {
			match, candidate = strings.ToLower(wire), strings.ToLower(prefix)
		}
		if (match == candidate || strings.HasPrefix(match, candidate+"/")) && len(prefix) > best {
			best, selected = len(prefix), root
		}
	}
	if selected == nil {
		return value, nil
	}
	remainder := strings.TrimPrefix(wire[best:], "/")
	if remainder == ".." || strings.HasPrefix(remainder, "../") || strings.Contains(remainder, "/../") || strings.HasSuffix(remainder, "/..") {
		return "", fmt.Errorf("legacy path escapes its mapped root")
	}
	result := filepath.Join(m.base, filepath.FromSlash(selected.To), filepath.FromSlash(remainder))
	return filepath.Abs(result)
}
