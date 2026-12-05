package utils

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathMapUsesExplicitBoundaryAndLongestRoot(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "locations.json")
	data := []byte(`{"schema":1,"roots":[{"from":"E:/data","to":"copied"},{"from":"E:/data/shared","to":"special"},{"from":"/old/posix","to":"posix-copy"}]}`)
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	mapping, err := LoadPathMap(path)
	if err != nil {
		t.Fatal(err)
	}
	for input, want := range map[string]string{
		`e:\data\run\file`:    filepath.Join(directory, "copied", "run", "file"),
		`E:/data/shared/file`: filepath.Join(directory, "special", "file"),
		`E:/data-extra/file`:  `E:/data-extra/file`,
		`/old/posix/run/file`: filepath.Join(directory, "posix-copy", "run", "file"),
	} {
		got, err := mapping.Resolve(input)
		if err != nil || got != want {
			t.Fatalf("%s: %s %v, want %s", input, got, err, want)
		}
	}
	if _, err := mapping.Resolve(`E:/data/../other`); err == nil {
		t.Fatal("escaped mapping root")
	}
}
