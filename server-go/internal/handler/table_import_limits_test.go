package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

func limitsPath() string { return "/api/schema/" + importProject + "/import/limits" }

func TestImportLimitsAnswerThePlansAllowance(t *testing.T) {
	f := newImportFixture(t)
	rec := f.do(httptest.NewRequest(http.MethodGet, limitsPath(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	var got tableimport.Limits
	decode(t, rec, &got)
	want := smallImportLimits()
	if got.MaxBytes != want.MaxBytes || got.MaxRows != want.MaxRows || got.MaxColumns != want.MaxColumns || got.MaxXLSXBytes != want.MaxXLSXBytes {
		t.Fatalf("limits = %+v, want %+v", got, want)
	}
}

func TestImportLimitsRefuseWhenThePlanCannotBeRead(t *testing.T) {
	h := NewTableImportHandler(&fakeImportTarget{}, func(context.Context, string) (tableimport.Limits, error) {
		return tableimport.Limits{}, errors.New("db down")
	}, nil, &sdkKeyAudit{})
	rec := httptest.NewRecorder()
	h.Limits(rec, httptest.NewRequest(http.MethodGet, limitsPath(), nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", rec.Code)
	}
}

// The browser's own check is a courtesy: the server refuses an over-limit file on its own.
func TestImportRefusesAnOverLimitFileWithoutTheBrowser(t *testing.T) {
	f := newImportFixture(t)
	big := make([]byte, int(smallImportLimits().MaxBytes)+4096)
	for i := range big {
		big[i] = 'a'
	}
	rec := f.do(multipartRequest(t, previewPath(), formPart{"file", "big.csv", string(big)}))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("an over-size file: got %d %s", rec.Code, rec.Body.String())
	}
}
