package domain

import "testing"

const testContainer = "prj-abcdefghijkl"

func TestVaultPathPerService(t *testing.T) {
	cache, err := ServiceVaultPath(testContainer, "valkey", "vk-cache01", "password")
	if err != nil {
		t.Fatal(err)
	}
	if want := "projects/prj-abcdefghijkl/services/valkey/vk-cache01/password"; cache != want {
		t.Fatalf("path = %q, want %q", cache, want)
	}
	other, _ := ServiceVaultPath(testContainer, "valkey", "vk-cache02", "password")
	search, _ := ServiceVaultPath(testContainer, "opensearch", "vk-cache01", "password")
	elsewhere, _ := ServiceVaultPath("prj-zzzzzzzzzzzz", "valkey", "vk-cache01", "password")
	for name, path := range map[string]string{"same kind, other service": other, "other kind": search, "other container": elsewhere} {
		if path == cache {
			t.Errorf("%s shares a path with the first service: %q", name, path)
		}
	}
}

func TestVaultPathPerServiceRefusesAnythingThatCouldEscape(t *testing.T) {
	cases := map[string][4]string{
		"legacy database id as container": {"proj-abc", "valkey", "vk-1", "password"},
		"traversal in service":            {testContainer, "valkey", "../x", "password"},
		"slash in secret":                 {testContainer, "valkey", "vk-1", "a/b"},
		"slash in kind":                   {testContainer, "val/key", "vk-1", "password"},
		"empty service":                   {testContainer, "valkey", "", "password"},
		"upper case kind":                 {testContainer, "Valkey", "vk-1", "password"},
		"empty secret":                    {testContainer, "valkey", "vk-1", ""},
		"slash and traversal in service":  {testContainer, "valkey", "vk/../x", "password"},
		"upper case service":              {testContainer, "valkey", "VK-1", "password"},
		"dot in service":                  {testContainer, "valkey", "vk.1", "password"},
		"container too short":             {"prj-abc", "valkey", "vk-1", "password"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if path, err := ServiceVaultPath(c[0], c[1], c[2], c[3]); err == nil {
				t.Fatalf("accepted %q", path)
			}
		})
	}
}

// The database credential paths in use today do not move.
func TestVaultPathPerServiceLeavesDatabasePathsAlone(t *testing.T) {
	path, err := ServiceVaultPath(testContainer, "valkey", "vk-1", "password")
	if err != nil {
		t.Fatal(err)
	}
	if IsDatabaseVaultPath(path) {
		t.Errorf("a service path must never read as a database path: %q", path)
	}
	if !IsDatabaseVaultPath("projects/proj-x1y2z3/credentials/app") {
		t.Error("the legacy database credential path is still a database path")
	}
}
