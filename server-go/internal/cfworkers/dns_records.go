package cfworkers

import (
	"context"
	"errors"
	"net/http"
	"regexp"
)

// recordIDPattern is a Cloudflare DNS record id: 32 hex characters, so no
// path separator or escape can reach the URL.
var recordIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

const dnsRecordsPath = "dns_records"

var errInvalidRecordID = errors.New("invalid cloudflare DNS record id")

// CreateDNSRecordWithTTL adds record with the TTL given in seconds.
func (z *ZoneClient) CreateDNSRecordWithTTL(ctx context.Context, record DNSRecord, ttl int) (DNSRecord, error) {
	record.ID = ""
	record.TTL = ttl
	var out DNSRecord
	err := z.send(ctx, http.MethodPost, z.zonePath(dnsRecordsPath), record, &out)
	return out, err
}

// UpdateDNSRecord replaces the record with that id.
func (z *ZoneClient) UpdateDNSRecord(ctx context.Context, id string, record DNSRecord) (DNSRecord, error) {
	if !recordIDPattern.MatchString(id) {
		return DNSRecord{}, errInvalidRecordID
	}
	record.ID = ""
	var out DNSRecord
	err := z.send(ctx, http.MethodPut, z.zonePath(dnsRecordsPath, id), record, &out)
	return out, err
}

// DeleteDNSRecord removes the record with that id; one already gone is deleted.
func (z *ZoneClient) DeleteDNSRecord(ctx context.Context, id string) error {
	if !recordIDPattern.MatchString(id) {
		return errInvalidRecordID
	}
	err := z.send(ctx, http.MethodDelete, z.zonePath(dnsRecordsPath, id), nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}
