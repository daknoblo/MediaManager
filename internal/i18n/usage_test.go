package i18n

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A message that is asked for but does not exist would show its key.
func TestUsedMessagesExist(t *testing.T) {
	catalog, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	single := regexp.MustCompile(`\.T\("([^"]+[^".])"`)
	counted := regexp.MustCompile(`[pP]lural\((?:t|[\w.]+\.T), "([^"]+)"`)
	seen := 0
	err = filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, "_templ.go") ||
			(filepath.Ext(path) != ".go" && filepath.Ext(path) != ".templ") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var keys []string
		for _, m := range single.FindAllSubmatch(raw, -1) {
			keys = append(keys, string(m[1]))
		}
		for _, m := range counted.FindAllSubmatch(raw, -1) {
			keys = append(keys, string(m[1]), string(m[1])+".one")
		}
		for _, key := range keys {
			seen++
			if _, ok := catalog.messages["en"][key]; !ok {
				t.Errorf("%s: message %q does not exist", path, key)
			}
		}
		return nil
	})
	if err != nil || seen < 100 {
		t.Fatalf("read %d messages, err=%v", seen, err)
	}
}
