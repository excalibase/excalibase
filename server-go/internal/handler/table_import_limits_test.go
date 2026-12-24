package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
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

func standardPlanImports(f *importFixture) tableimport.Limits {
	lim, _ := tableimport.ForTier(domain.Standard)
	f.handler.limits = func(context.Context, string) (tableimport.Limits, error) { return lim, nil }
	return lim
}

// EXC-1255: the edge in front of the platform takes a file of 50 MiB at most,
// so a bigger plan allowance must not be offered for an upload.
func TestImportLimitsNeverOfferMoreThanAnUploadCanCarry(t *testing.T) {
	f := newImportFixture(t)
	plan := standardPlanImports(f)

	rec := f.do(httptest.NewRequest(http.MethodGet, "/api/schema/"+importProject+"/import/limits", nil))

	var got tableimport.Limits
	decode(t, rec, &got)
	if got.MaxBytes != tableimport.MaxUploadBytes || got.MaxRows != plan.MaxRows || got.MaxXLSXBytes != plan.MaxXLSXBytes {
		t.Fatalf("limits = %+v", got)
	}
}

func TestImportRefusesAnUploadOverTheUploadCeiling(t *testing.T) {
	f := newImportFixture(t)
	standardPlanImports(f)
	big := "a\n" + strings.Repeat("1\n", int(tableimport.MaxUploadBytes/2))

	rec := f.do(multipartRequest(t, importPath(), formPart{"options", "", validImportOptions}, formPart{"file", "big.csv", big}))

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
	if f.target.calls != 0 {
		t.Fatal("an over-limit upload was loaded")
	}
}

// A Google Sheet is fetched by the server, so it keeps the plan's size.
func TestImportFromSheetsKeepsThePlansSize(t *testing.T) {
	f := newImportFixture(t)
	plan := standardPlanImports(f)

	rec := f.do(sheetsRequestFor(t, previewPath(), map[string]any{"sheetsUrl": "https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit", "hasHeader": true}))

	if rec.Code != http.StatusOK || f.sheets.asked != plan.MaxBytes {
		t.Fatalf("code = %d asked = %d body = %s", rec.Code, f.sheets.asked, rec.Body)
	}
}
