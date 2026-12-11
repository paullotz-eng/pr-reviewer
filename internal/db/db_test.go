package db

import (
	"os"
	"path/filepath"
	"testing"
)

type rec struct {
	Name string `json:"name"`
}

func TestTable(t *testing.T) {
	dir := t.TempDir()
	d := MustOpen(filepath.Join(dir, "test.db"))
	tab := NewTable[rec](d, "reviews")
	tab.Put("a", &rec{"one"})
	tab.Put("a", &rec{"two"}) // replaces
	tab.Put("b", &rec{"b"})
	tab.Delete("b")
	d.Close()

	d = MustOpen(filepath.Join(dir, "test.db")) // survives a restart
	all := NewTable[rec](d, "reviews").All()
	if len(all) != 1 || all["a"].Name != "two" {
		t.Errorf("All = %v", all)
	}
}

func TestImport(t *testing.T) {
	dir := t.TempDir()
	d := MustOpen(filepath.Join(dir, "test.db"))
	tab := NewTable[rec](d, "reviews")
	tab.Put("a", &rec{"newer"})

	path := filepath.Join(dir, "reviews.json")
	os.WriteFile(path, []byte(`{"a": {"name": "older"}, "b": {"name": "b"}}`), 0o600)
	tab.Import(path, "")
	all := tab.All()
	if len(all) != 2 || all["a"].Name != "newer" || all["b"].Name != "b" {
		t.Errorf("after import: %v", all)
	}
	if _, err := os.Stat(path + ".imported"); err != nil {
		t.Errorf("file not renamed: %v", err)
	}

	single := filepath.Join(dir, "usage.json")
	os.WriteFile(single, []byte(`{"name": "u"}`), 0o600)
	usage := NewTable[rec](d, "usage")
	usage.Import(single, "latest")
	if u := usage.All()["latest"]; u == nil || u.Name != "u" {
		t.Errorf("single import: %v", usage.All())
	}

	bad := filepath.Join(dir, "drafts.json")
	os.WriteFile(bad, []byte(`not json`), 0o600)
	NewTable[rec](d, "drafts").Import(bad, "")
	if _, err := os.Stat(bad); err != nil {
		t.Error("a file that doesn't parse should be left alone")
	}
}
