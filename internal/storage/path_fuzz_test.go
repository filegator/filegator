package storage

import (
	"strings"
	"testing"
)

func FuzzCleanPath(f *testing.F) {
	seeds := []string{
		"", "/", "a", "/a/b", "../etc/passwd", "/a/../../b", "/a/../b",
		`\..\x`, `\\server\share`, "a/./b", "//a///b", "/a\x00b", "/...",
		"/a/\u202e/b",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		clean, err := CleanPath(p)
		if err != nil {
			if clean != "" {
				t.Fatalf("CleanPath(%q) returned %q with error %v", p, clean, err)
			}
			return
		}
		if !strings.HasPrefix(clean, "/") {
			t.Fatalf("CleanPath(%q) = %q, want leading slash", p, clean)
		}
		if strings.ContainsRune(clean, 0) || strings.Contains(clean, `\`) {
			t.Fatalf("CleanPath(%q) = %q contains NUL or backslash", p, clean)
		}
		for _, seg := range strings.Split(clean, "/") {
			if seg == "." || seg == ".." {
				t.Fatalf("CleanPath(%q) = %q contains %q segment", p, clean, seg)
			}
		}
		again, err := CleanPath(clean)
		if err != nil || again != clean {
			t.Fatalf("CleanPath not idempotent: %q -> %q, then %q (%v)", p, clean, again, err)
		}
	})
}

func FuzzValidateName(f *testing.F) {
	for _, seed := range []string{"", ".", "..", "a", "a/b", `a\b`, "a\x00b", ".hidden", "report.pdf", "..x"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		err := ValidateName(name)
		if err != nil {
			return
		}
		if name == "" || name == "." || name == ".." {
			t.Fatalf("ValidateName accepted reserved name %q", name)
		}
		if strings.ContainsAny(name, "/\\\x00") {
			t.Fatalf("ValidateName accepted separator/NUL in %q", name)
		}
	})
}
