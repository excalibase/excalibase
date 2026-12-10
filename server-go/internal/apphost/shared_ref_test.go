package apphost

import (
	"errors"
	"strings"
	"testing"
)

func lookupFrom(values map[string]string) func(string) (string, error) {
	return func(name string) (string, error) {
		value, found := values[name]
		if !found {
			return "", ErrSharedVariableUnknown
		}
		return value, nil
	}
}

func TestExpandSharedReplacesEveryReference(t *testing.T) {
	values := map[string]string{"API_KEY": "k-1", "REGION": "eu", "A": "1"}
	cases := map[string]string{
		"${{shared.API_KEY}}":   "k-1",
		"${{ shared.API_KEY }}": "k-1",
		"https://x/${{shared.REGION}}/v1?k=${{ shared.API_KEY }}": "https://x/eu/v1?k=k-1",
		"plain": "plain",
		"":      "",
		// Not ours: left exactly as written, so existing values keep working.
		"${{ github.actor }}":    "${{ github.actor }}",
		"${{ db.DATABASE_URL }}": "${{ db.DATABASE_URL }}",
		"${{ unclosed":           "${{ unclosed",
		// An outer ${{ that is not ours does not hide a reference inside it.
		"${{ x ${{ shared.A }}":  "${{ x 1",
		"${{ x }} ${{shared.A}}": "${{ x }} 1",
		// A resolved value is never scanned again.
		"${{shared.NESTED}}": "${{shared.REGION}}",
	}
	values["NESTED"] = "${{shared.REGION}}"
	for in, want := range cases {
		got, err := ExpandShared(in, lookupFrom(values))
		if err != nil || got != want {
			t.Errorf("ExpandShared(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestExpandSharedRefusesAnUnknownName(t *testing.T) {
	_, err := ExpandShared("a-${{shared.MISSING}}", lookupFrom(nil))
	if !errors.Is(err, ErrSharedVariableUnknown) || !strings.Contains(err.Error(), `"MISSING"`) {
		t.Fatalf("err = %v, want the unknown name said", err)
	}
}

func TestExpandSharedRefusesAMalformedReference(t *testing.T) {
	for _, in := range []string{"${{shared.}}", "${{ shared.9X }}", "${{shared.a-b}}", "${{shared.A B}}", "${{shared.A", "${{ shared.A } }", "${{ x ${{ shared.9 }}", "${{ x ${{ shared.A"} {
		if _, err := ExpandShared(in, lookupFrom(map[string]string{"A": "1"})); !errors.Is(err, ErrSharedReferenceInvalid) {
			t.Errorf("%q: err = %v, want ErrSharedReferenceInvalid", in, err)
		}
	}
}

func TestExpandSharedPassesALookupFailureOn(t *testing.T) {
	boom := errors.New("vault down")
	_, err := ExpandShared("${{shared.A}}", func(string) (string, error) { return "", boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestHasSharedRef(t *testing.T) {
	for in, want := range map[string]bool{"${{shared.A}}": true, "x ${{ shared.A }}": true, "${{ db.X }}": false, "shared.A": false, "": false, "${{shared.": true} {
		if got := HasSharedRef(in); got != want {
			t.Errorf("HasSharedRef(%q) = %v, want %v", in, got, want)
		}
	}
}
