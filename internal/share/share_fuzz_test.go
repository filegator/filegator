package share

import (
	"bytes"
	"testing"
	"time"
)

func FuzzManagerOpen(f *testing.F) {
	key := bytes.Repeat([]byte{0x33}, KeyBytes)
	m, err := NewManager(key)
	if err != nil {
		f.Fatal(err)
	}
	valid, _, err := m.Issue(Spec{
		Kind: KindFile, Path: "/alice/docs/report.txt", Backend: "backend",
		Owner: "alice", OwnerName: "Alice", Lifetime: time.Hour,
	})
	if err != nil {
		f.Fatal(err)
	}
	for _, seed := range []string{
		valid, "v1.", "v1.eA", "v2." + valid[3:], "not-a-token",
		"v1." + string(bytes.Repeat([]byte{0xff}, 64)),
	} {
		f.Add(seed, "backend")
	}
	f.Add(valid, "other-backend")
	f.Add(valid, "")

	f.Fuzz(func(t *testing.T, token, backend string) {
		grant, err := m.Open(token, backend)
		if err != nil {
			return
		}
		if grant.Path == "" || !validPath(grant.Path) {
			t.Fatalf("Open accepted invalid path %q", grant.Path)
		}
		if grant.Kind != KindFile && grant.Kind != KindFolder {
			t.Fatalf("Open accepted invalid kind %q", grant.Kind)
		}
	})
}
