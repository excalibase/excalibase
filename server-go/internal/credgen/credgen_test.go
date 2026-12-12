package credgen

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfReadsTheStampOfTheAskedAccountOnly(t *testing.T) {
	ctx := With(With(context.Background(), "owner", 3), "other", 7)
	if generation, ok := Of(ctx, "owner"); !ok || generation != 3 {
		t.Fatalf("owner = %d, %v", generation, ok)
	}
	if generation, ok := Of(ctx, "other"); !ok || generation != 7 {
		t.Fatalf("other = %d, %v", generation, ok)
	}
	if _, ok := Of(ctx, "stranger"); ok {
		t.Fatal("an account the request never read has no generation")
	}
}

func TestTheNewestStampForAnAccountWins(t *testing.T) {
	ctx := With(With(context.Background(), "owner", 1), "owner", 2)
	if generation, _ := Of(ctx, "owner"); generation != 2 {
		t.Fatalf("generation = %d", generation)
	}
}

func TestHoldRefusesAnUnstampedMakerWithoutTouchingTheDatabase(t *testing.T) {
	if err := Hold(context.Background(), nil, "owner"); err != ErrUnstamped {
		t.Fatalf("err = %v", err)
	}
}

// A service account has no generation: what it makes is tied to the key it signed in with.
func TestAServiceAccountIsStampedWithItsKey(t *testing.T) {
	ctx := WithServiceKey(context.Background(), "service-account:sa-1", "EXSKA1")
	if keyID, ok := KeyOf(ctx, "service-account:sa-1"); !ok || keyID != "EXSKA1" {
		t.Fatalf("key = %q, %v", keyID, ok)
	}
	if _, ok := Of(ctx, "service-account:sa-1"); ok {
		t.Fatal("a service account has no credential generation")
	}
	if _, ok := KeyOf(With(context.Background(), "owner", 1), "owner"); ok {
		t.Fatal("a user is not stamped with a key")
	}
}

// testSupport is code only tests build: the shared test helpers.
func testSupport(path string) bool {
	return strings.Contains(filepath.ToSlash(path), "internal/testutil/")
}

// Unchecked exists for tests only: no file a binary is built from may call it.
func TestOnlyTestsSkipTheCheck(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || testSupport(path) {
			return err
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(source), "credgen.Unchecked(") {
			t.Errorf("%s skips the credential generation check", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
