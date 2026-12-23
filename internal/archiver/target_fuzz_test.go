package archiver

import (
	"path"
	"strings"
	"testing"
)

func FuzzEntryTarget(f *testing.F) {
	seeds := []string{
		"a.txt", "dir/file.txt", "dir/", "../escape", "a/../../b",
		"/etc/passwd", `..\..\escape`, "a\\b", "a\x00b", ".",
		"./a", "dir/../file", "dir//file", strings.Repeat("a/", 300),
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		target, err := entryTarget("/dest", name)
		if err != nil {
			return
		}
		if !strings.HasPrefix(target, "/") {
			t.Fatalf("entryTarget(%q) = %q, want absolute", name, target)
		}
		if target != "/dest" && !strings.HasPrefix(target, "/dest/") {
			t.Fatalf("entryTarget(%q) = %q escaped /dest", name, target)
		}
		if path.Clean(target) != target {
			t.Fatalf("entryTarget(%q) = %q is not clean", name, target)
		}
		if strings.ContainsRune(target, 0) {
			t.Fatalf("entryTarget(%q) = %q contains NUL", name, target)
		}
		for _, seg := range strings.Split(target, "/") {
			if seg == ".." || seg == "." {
				t.Fatalf("entryTarget(%q) = %q contains %q segment", name, target, seg)
			}
		}
	})
}
