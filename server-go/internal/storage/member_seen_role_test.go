package storage_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

func TestSeenRoleRefusal(t *testing.T) {
	roles := []string{"owner", "admin", "developer", "viewer", "custom"}
	for _, held := range roles {
		for _, seen := range roles {
			// A person without a member row is listed as custom.
			row := held
			if held == "custom" {
				row = ""
			}
			err := storage.SeenRoleRefusal(row, "", seen)
			if held == seen && err != nil {
				t.Errorf("held %s seen %s: %v, want allowed", held, seen, err)
			}
			if held != seen && !errors.Is(err, storage.ErrRoleMoved) {
				t.Errorf("held %s seen %s: %v, want ErrRoleMoved", held, seen, err)
			}
		}
	}
}

func TestSeenRoleRefusalWithoutOrWithAnOddSeenRole(t *testing.T) {
	if err := storage.SeenRoleRefusal("admin", "", ""); err != nil {
		t.Errorf("a caller that sends nothing: %v", err)
	}
	for _, seen := range []string{"emperor", "Admin", " admin", strings.Repeat("a", 1<<20)} {
		if err := storage.SeenRoleRefusal("admin", "", seen); !errors.Is(err, storage.ErrRoleMoved) {
			t.Errorf("seen %.20q: %v, want ErrRoleMoved", seen, err)
		}
	}
}

func TestSeenRoleOfACustomPersonNamesTheirOrgWidePolicy(t *testing.T) {
	for _, tc := range []struct {
		row, held, seen string
		allowed         bool
	}{
		{"", "ViewerAccess", "custom:ViewerAccess", true},
		{"", "ViewerAccess", "custom", true}, // a caller that does not name it
		{"", "ViewerAccess", "custom:AdminAccess", false},
		{"", "ViewerAccess", "custom:", false},
		{"", "", "custom:", true},
		{"", "", "custom:AdminAccess", false},
		{"admin", "AdminAccess", "custom:AdminAccess", false},
	} {
		err := storage.SeenRoleRefusal(tc.row, tc.held, tc.seen)
		if tc.allowed != (err == nil) || err != nil && !errors.Is(err, storage.ErrRoleMoved) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
