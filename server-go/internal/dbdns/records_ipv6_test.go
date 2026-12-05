package dbdns

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/cfworkers"
)

const (
	dbIPv6      = "2001:db8:0:2a:db00::10"
	otherDBIPv6 = "2001:db8:0:2a:db00::11"
)

func TestPointHostIPv6CreatesOneUnproxiedAAAARecord(t *testing.T) {
	zone := &fakeZone{}
	records := newRecords(t, zone)
	if err := records.PointHostIPv6(context.Background(), host, dbIPv6); err != nil {
		t.Fatal(err)
	}
	if len(zone.records) != 1 {
		t.Fatalf("records = %+v", zone.records)
	}
	got := zone.records[0]
	if got.Type != "AAAA" || got.Content != dbIPv6 || got.TTL != RecordTTL || got.Proxied {
		t.Fatalf("record = %+v", got)
	}
	if address, err := records.HostIPv6Address(context.Background(), host); err != nil || address != dbIPv6 {
		t.Fatalf("read back = %q, %v", address, err)
	}
}

func TestPointHostIPv6TakesOnlyAnIPv6Address(t *testing.T) {
	records := newRecords(t, &fakeZone{})
	for _, bad := range []string{quarantine, "::ffff:203.0.113.20", "", "2001:db8::/64", "not-an-ip"} {
		if err := records.PointHostIPv6(context.Background(), host, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A and AAAA at one name are both this platform's; each call touches its own type only.
func TestAddressRecordsOfEachFamilyLeaveTheOtherAlone(t *testing.T) {
	zone := &fakeZone{records: []cfworkers.DNSRecord{
		{ID: firstID, Type: "A", Name: host, Content: quarantine, TTL: RecordTTL},
		{ID: secondID, Type: "AAAA", Name: host, Content: otherDBIPv6, TTL: RecordTTL},
	}}
	records := newRecords(t, zone)
	ctx := context.Background()
	if err := records.PointHostIPv6(ctx, host, dbIPv6); err != nil {
		t.Fatal(err)
	}
	if address, err := records.HostAddress(ctx, host); err != nil || address != quarantine {
		t.Fatalf("A = %q, %v", address, err)
	}
	if err := records.ClearHost(ctx, host); err != nil {
		t.Fatal(err)
	}
	if address, err := records.HostIPv6Address(ctx, host); err != nil || address != dbIPv6 {
		t.Fatalf("AAAA after clearing A = %q, %v", address, err)
	}
	if err := records.ClearHostIPv6(ctx, host); err != nil {
		t.Fatal(err)
	}
	if len(zone.records) != 0 {
		t.Fatalf("left = %+v", zone.records)
	}
}

func TestAAAARecordsRefuseForeignTypesAndOtherNames(t *testing.T) {
	zone := &fakeZone{records: []cfworkers.DNSRecord{{ID: firstID, Type: "CNAME", Name: host, Content: "elsewhere.example.net"}}}
	records := newRecords(t, zone)
	ctx := context.Background()
	if err := records.PointHostIPv6(ctx, host, dbIPv6); !errors.Is(err, ErrForeignRecord) {
		t.Fatalf("point = %v", err)
	}
	if err := records.ClearHostIPv6(ctx, host); !errors.Is(err, ErrForeignRecord) {
		t.Fatalf("clear = %v", err)
	}
	if _, err := records.HostIPv6Address(ctx, host); !errors.Is(err, ErrForeignRecord) {
		t.Fatalf("read = %v", err)
	}
	if err := records.PointHostIPv6(ctx, "*."+suffix, dbIPv6); !errors.Is(err, ErrOutsideZone) {
		t.Fatalf("wildcard = %v", err)
	}
}

func TestRecordCurrentMeansTheAddressTheShortTTLAndNotProxied(t *testing.T) {
	cases := map[string]struct {
		record cfworkers.DNSRecord
		want   bool
	}{
		"as written":      {cfworkers.DNSRecord{ID: "1", Type: "AAAA", Name: host, Content: dbIPv6, TTL: RecordTTL}, true},
		"proxied":         {cfworkers.DNSRecord{ID: "1", Type: "AAAA", Name: host, Content: dbIPv6, TTL: RecordTTL, Proxied: true}, false},
		"automatic TTL":   {cfworkers.DNSRecord{ID: "1", Type: "AAAA", Name: host, Content: dbIPv6, TTL: 1}, false},
		"another address": {cfworkers.DNSRecord{ID: "1", Type: "AAAA", Name: host, Content: otherDBIPv6, TTL: RecordTTL}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			records := newRecords(t, &fakeZone{records: []cfworkers.DNSRecord{tc.record}})
			got, err := records.HostIPv6RecordCurrent(context.Background(), host, dbIPv6)
			if err != nil || got != tc.want {
				t.Fatalf("current = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
	twoRecords := &fakeZone{records: []cfworkers.DNSRecord{
		{ID: "1", Type: "AAAA", Name: host, Content: dbIPv6, TTL: RecordTTL},
		{ID: "2", Type: "AAAA", Name: host, Content: otherDBIPv6, TTL: RecordTTL},
	}}
	if got, err := newRecords(t, twoRecords).HostIPv6RecordCurrent(context.Background(), host, dbIPv6); err != nil || got {
		t.Fatalf("two records, the first correct, is not current: %v, %v", got, err)
	}
	if got, err := newRecords(t, &fakeZone{}).HostIPv6RecordCurrent(context.Background(), host, dbIPv6); err != nil || got {
		t.Fatalf("no record is not current: %v, %v", got, err)
	}
}

func TestARecordCurrentMeansTheAddressTheShortTTLAndNotProxied(t *testing.T) {
	good := cfworkers.DNSRecord{ID: "1", Type: "A", Name: host, Content: quarantine, TTL: RecordTTL}
	proxied := good
	proxied.Proxied = true
	if got, err := newRecords(t, &fakeZone{records: []cfworkers.DNSRecord{good}}).HostRecordCurrent(context.Background(), host, quarantine); err != nil || !got {
		t.Fatalf("as written: %v, %v", got, err)
	}
	if got, err := newRecords(t, &fakeZone{records: []cfworkers.DNSRecord{proxied}}).HostRecordCurrent(context.Background(), host, quarantine); err != nil || got {
		t.Fatalf("proxied: %v, %v", got, err)
	}
}
