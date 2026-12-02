package cfworkers

import (
	"context"
	"net/http"
	"testing"
)

const testRecordID = "372e67954025e0ba6aaa6d586b9e0b59"

func TestCreateDNSRecordWithTTLKeepsTheTTLAsked(t *testing.T) {
	fake, client := newZoneFake(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		writeRaw(w, 200, `{"id":"`+testRecordID+`","type":"A","name":"proj-a.db.example.com","content":"203.0.113.20","ttl":60}`)
	})
	record := DNSRecord{ID: "ignored", Type: "A", Name: "proj-a.db.example.com", Content: "203.0.113.20"}
	created, err := client.CreateDNSRecordWithTTL(context.Background(), record, 60)
	if err != nil || created.ID != testRecordID {
		t.Fatalf("created = %+v, %v", created, err)
	}
	got := fake.requests[0]
	if got.method != http.MethodPost || got.path != "/client/v4/zones/"+testZone+"/dns_records" {
		t.Fatalf("request = %s %s", got.method, got.path)
	}
	if string(got.body) != `{"type":"A","name":"proj-a.db.example.com","content":"203.0.113.20","proxied":false,"ttl":60}` {
		t.Fatalf("body = %s", got.body)
	}
}

func TestUpdateDNSRecordPutsTheWholeRecordAtItsID(t *testing.T) {
	fake, client := newZoneFake(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		writeRaw(w, 200, `{"id":"`+testRecordID+`","type":"A","name":"proj-a.db.example.com","content":"203.0.113.21","ttl":60}`)
	})
	record := DNSRecord{Type: "A", Name: "proj-a.db.example.com", Content: "203.0.113.21", TTL: 60}
	if _, err := client.UpdateDNSRecord(context.Background(), testRecordID, record); err != nil {
		t.Fatalf("UpdateDNSRecord: %v", err)
	}
	got := fake.requests[0]
	if got.method != http.MethodPut || got.path != "/client/v4/zones/"+testZone+"/dns_records/"+testRecordID {
		t.Fatalf("request = %s %s", got.method, got.path)
	}
	if string(got.body) != `{"type":"A","name":"proj-a.db.example.com","content":"203.0.113.21","proxied":false,"ttl":60}` {
		t.Fatalf("body = %s", got.body)
	}
}

func TestDeleteDNSRecordDeletesByIDAndAMissingOneIsGone(t *testing.T) {
	status := 200
	fake, client := newZoneFake(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		writeRaw(w, status, `{"id":"`+testRecordID+`"}`)
	})
	if err := client.DeleteDNSRecord(context.Background(), testRecordID); err != nil {
		t.Fatalf("DeleteDNSRecord: %v", err)
	}
	if got := fake.requests[0]; got.method != http.MethodDelete || got.path != "/client/v4/zones/"+testZone+"/dns_records/"+testRecordID {
		t.Fatalf("request = %s %s", got.method, got.path)
	}
	status = 404
	if err := client.DeleteDNSRecord(context.Background(), testRecordID); err != nil {
		t.Fatalf("a record already gone must delete cleanly: %v", err)
	}
	status = 403
	if err := client.DeleteDNSRecord(context.Background(), testRecordID); err == nil {
		t.Fatal("a refusal must be an error")
	}
}

func TestDNSRecordIDsThatAreNotCloudflaresShapeNeverReachTheURL(t *testing.T) {
	fake, client := newZoneFake(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) { writeRaw(w, 200, `{}`) })
	for _, id := range []string{"", "../custom_hostnames", "ABC", testRecordID + "/x"} {
		if err := client.DeleteDNSRecord(context.Background(), id); err == nil {
			t.Errorf("delete %q accepted", id)
		}
		if _, err := client.UpdateDNSRecord(context.Background(), id, DNSRecord{}); err == nil {
			t.Errorf("update %q accepted", id)
		}
	}
	if len(fake.requests) != 0 {
		t.Fatalf("%d requests sent for refused ids", len(fake.requests))
	}
}
