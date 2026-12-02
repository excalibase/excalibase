package domain

import "testing"

func servableRecord() map[string]string {
	return map[string]string{
		"engine": "documentdb", "tls": "required", "host": "h", "port": "10260", "database": "appdb",
		"username": "u", "password": "p", "sslrootcert": "-----BEGIN CERTIFICATE-----", "collections": `[{"name":"orders"}]`,
	}
}

func TestDocumentRecordServable(t *testing.T) {
	if !DocumentRecordServable(servableRecord()) {
		t.Fatal("a complete record with declared collections is servable")
	}
	for _, key := range []string{"engine", "tls", "host", "port", "database", "username", "password", "sslrootcert", "collections"} {
		record := servableRecord()
		delete(record, key)
		if DocumentRecordServable(record) {
			t.Errorf("a record without %s was served", key)
		}
	}
	wrong := servableRecord()
	wrong["engine"] = "mysql"
	if DocumentRecordServable(wrong) {
		t.Error("another engine's record was served as a document record")
	}
	for _, empty := range []string{"", "[]", " [ ] ", "null", "{}", "text"} {
		record := servableRecord()
		record["collections"] = empty
		if DocumentRecordServable(record) {
			t.Errorf("collections %q counted as declared", empty)
		}
	}
	if DocumentRecordServable(nil) {
		t.Error("no record is servable")
	}
}
