package dbdns

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/cfworkers"
)

const (
	suffix     = "db.example.com"
	host       = "proj-a.db.example.com"
	quarantine = "203.0.113.20"
	otherIPv4  = "203.0.113.21"
	firstID    = "00000000000000000000000000000001"
	secondID   = "00000000000000000000000000000002"
)

// fakeZone is a zone in memory; every call is recorded.
type fakeZone struct {
	records []cfworkers.DNSRecord
	calls   []string
	nextID  int
	failOn  string
}

func (f *fakeZone) fail(call string) error {
	f.calls = append(f.calls, call)
	if f.failOn == call {
		return errors.New("cloudflare answered 500")
	}
	return nil
}

func (f *fakeZone) DNSRecords(_ context.Context, name string) ([]cfworkers.DNSRecord, error) {
	if err := f.fail("list"); err != nil {
		return nil, err
	}
	var out []cfworkers.DNSRecord
	for _, record := range f.records {
		if record.Name == name {
			out = append(out, record)
		}
	}
	return out, nil
}

func (f *fakeZone) CreateDNSRecordWithTTL(_ context.Context, record cfworkers.DNSRecord, ttl int) (cfworkers.DNSRecord, error) {
	if err := f.fail("create"); err != nil {
		return cfworkers.DNSRecord{}, err
	}
	f.nextID++
	record.ID, record.TTL = fmt.Sprintf("%032x", 100+f.nextID), ttl
	f.records = append(f.records, record)
	return record, nil
}

func (f *fakeZone) UpdateDNSRecord(_ context.Context, id string, record cfworkers.DNSRecord) (cfworkers.DNSRecord, error) {
	if err := f.fail("update"); err != nil {
		return cfworkers.DNSRecord{}, err
	}
	for i := range f.records {
		if f.records[i].ID == id {
			record.ID = id
			f.records[i] = record
			return record, nil
		}
	}
	return cfworkers.DNSRecord{}, errors.New("not found")
}

func (f *fakeZone) DeleteDNSRecord(_ context.Context, id string) error {
	if err := f.fail("delete"); err != nil {
		return err
	}
	kept := f.records[:0]
	for _, record := range f.records {
		if record.ID != id {
			kept = append(kept, record)
		}
	}
	f.records = kept
	return nil
}

func newRecords(t *testing.T, zone *fakeZone) *Records {
	t.Helper()
	records, err := New(zone, suffix)
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func TestNewRefusesNoZoneOrNoSuffix(t *testing.T) {
	if _, err := New(nil, suffix); err == nil {
		t.Error("no zone accepted")
	}
	if _, err := New(&fakeZone{}, " "); err == nil {
		t.Error("no suffix accepted")
	}
}

func TestPointHostCreatesOneUnproxiedARecordWithAShortTTL(t *testing.T) {
	zone := &fakeZone{}
	if err := newRecords(t, zone).PointHost(context.Background(), host, quarantine); err != nil {
		t.Fatal(err)
	}
	if len(zone.records) != 1 {
		t.Fatalf("records = %+v", zone.records)
	}
	got := zone.records[0]
	if got.Type != "A" || got.Name != host || got.Content != quarantine || got.Proxied || got.TTL != 60 {
		t.Fatalf("record = %+v", got)
	}
}

func TestPointHostRewritesAnExistingRecordAndDropsDuplicates(t *testing.T) {
	zone := &fakeZone{records: []cfworkers.DNSRecord{
		{ID: firstID, Type: "A", Name: host, Content: otherIPv4, TTL: 1},
		{ID: secondID, Type: "A", Name: host, Content: otherIPv4, TTL: 1},
	}}
	if err := newRecords(t, zone).PointHost(context.Background(), host, quarantine); err != nil {
		t.Fatal(err)
	}
	if len(zone.records) != 1 || zone.records[0].ID != firstID || zone.records[0].Content != quarantine || zone.records[0].TTL != 60 {
		t.Fatalf("records = %+v", zone.records)
	}
}

func TestPointHostLeavesAnAlreadyRightRecordAlone(t *testing.T) {
	zone := &fakeZone{records: []cfworkers.DNSRecord{{ID: firstID, Type: "A", Name: host, Content: quarantine, TTL: 60}}}
	if err := newRecords(t, zone).PointHost(context.Background(), host, quarantine); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(zone.calls) != "[list]" {
		t.Fatalf("calls = %v, want only the list", zone.calls)
	}
}

func TestARecordOfAnotherKindAtTheNameIsNeverTouched(t *testing.T) {
	zone := &fakeZone{records: []cfworkers.DNSRecord{{ID: firstID, Type: "CNAME", Name: host, Content: "elsewhere.example.net"}}}
	records := newRecords(t, zone)
	if err := records.PointHost(context.Background(), host, quarantine); !errors.Is(err, ErrForeignRecord) {
		t.Fatalf("point = %v, want ErrForeignRecord", err)
	}
	if err := records.ClearHost(context.Background(), host); !errors.Is(err, ErrForeignRecord) {
		t.Fatalf("clear = %v, want ErrForeignRecord", err)
	}
	if _, err := records.HostAddress(context.Background(), host); !errors.Is(err, ErrForeignRecord) {
		t.Fatalf("read = %v, want ErrForeignRecord", err)
	}
	if len(zone.records) != 1 || zone.records[0].Type != "CNAME" {
		t.Fatalf("records = %+v", zone.records)
	}
}

func TestOnlyAProjectNameUnderTheSuffixIsWritten(t *testing.T) {
	zone := &fakeZone{}
	records := newRecords(t, zone)
	for _, name := range []string{
		"*.db.example.com", "db.example.com", "a.b.db.example.com", "proj-a.db.example.com.evil.net",
		"proj-a.example.com", "proj-adb.example.com", "", "-x.db.example.com", "PROJ.db.example.com",
	} {
		if err := records.PointHost(context.Background(), name, quarantine); !errors.Is(err, ErrOutsideZone) {
			t.Errorf("point %q = %v, want ErrOutsideZone", name, err)
		}
		if err := records.ClearHost(context.Background(), name); !errors.Is(err, ErrOutsideZone) {
			t.Errorf("clear %q = %v, want ErrOutsideZone", name, err)
		}
	}
	if len(zone.calls) != 0 {
		t.Fatalf("calls = %v for refused names", zone.calls)
	}
}

func TestPointHostTakesOnlyAnIPv4Address(t *testing.T) {
	zone := &fakeZone{}
	for _, address := range []string{"", "2001:db8::1", "example.com", "203.0.113.300"} {
		if err := newRecords(t, zone).PointHost(context.Background(), host, address); err == nil {
			t.Errorf("address %q accepted", address)
		}
	}
	if len(zone.calls) != 0 {
		t.Fatalf("calls = %v", zone.calls)
	}
}

func TestHostAddressReadsTheRecordBackAndEmptyWhenNone(t *testing.T) {
	zone := &fakeZone{}
	records := newRecords(t, zone)
	if got, err := records.HostAddress(context.Background(), host); err != nil || got != "" {
		t.Fatalf("no record = %q, %v", got, err)
	}
	zone.records = []cfworkers.DNSRecord{{ID: firstID, Type: "A", Name: host, Content: quarantine}}
	if got, err := records.HostAddress(context.Background(), host); err != nil || got != quarantine {
		t.Fatalf("one record = %q, %v", got, err)
	}
	zone.records = append(zone.records, cfworkers.DNSRecord{ID: secondID, Type: "A", Name: host, Content: otherIPv4})
	if _, err := records.HostAddress(context.Background(), host); err == nil {
		t.Fatal("two answers must be an error, not one of them")
	}
}

func TestClearHostDeletesEveryARecordAtTheName(t *testing.T) {
	zone := &fakeZone{records: []cfworkers.DNSRecord{
		{ID: firstID, Type: "A", Name: host, Content: quarantine},
		{ID: secondID, Type: "A", Name: host, Content: otherIPv4},
	}}
	if err := newRecords(t, zone).ClearHost(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	if len(zone.records) != 0 {
		t.Fatalf("records = %+v", zone.records)
	}
}

func TestZoneFailuresAreReturned(t *testing.T) {
	for _, call := range []string{"list", "create"} {
		zone := &fakeZone{failOn: call}
		if err := newRecords(t, zone).PointHost(context.Background(), host, quarantine); err == nil {
			t.Errorf("a failed %s was swallowed", call)
		}
	}
	zone := &fakeZone{failOn: "delete", records: []cfworkers.DNSRecord{{ID: firstID, Type: "A", Name: host, Content: quarantine}}}
	if err := newRecords(t, zone).ClearHost(context.Background(), host); err == nil {
		t.Error("a failed delete was swallowed")
	}
}
