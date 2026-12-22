package logsafe

import "regexp"

// What a database's log carries of the platform's object store, which holds its backups and WAL: the store's
// address, the bucket and the key the archive command signs with. The customer reads the database's log, not
// the platform's storage (EXC-1070); the redaction runs on the server before the lines are sent.
const (
	storeMark  = "[object store]"
	secretMark = "[redacted]"
	urlBody    = `https?://[^\s"'\\,}\]]+`
	// keyValue is how a log writes a name and its value: key: value, key=value, "key":"value".
	keyValue = `["']?\s*[:=]\s*\\?["']?`
)

var storePatterns = []struct {
	pattern *regexp.Regexp
	replace string
}{
	{regexp.MustCompile(`s3://[^\s"'\\,}\]]+`), "s3://" + storeMark},
	{regexp.MustCompile(`(?i)(endpoint[-_ ]?url\W{1,6}|AWS_ENDPOINT_URL\W{0,3})` + urlBody), "${1}" + storeMark},
	{regexp.MustCompile(`(?i)https?://[^\s"'\\,}\]]*(?:r2\.cloudflarestorage\.com|amazonaws\.com|backblazeb2\.com)[^\s"'\\,}\]]*`), storeMark},
	{regexp.MustCompile(`(?i)((?:access[-_ ]?key[-_ ]?id|aws_access_key_id)` + keyValue + `)[A-Za-z0-9/+]{8,}`), "${1}" + secretMark},
	{regexp.MustCompile(`(?i)((?:secret[-_ ]?access[-_ ]?key|aws_secret_access_key)` + keyValue + `)[^\s"',}]+`), "${1}" + secretMark},
	{regexp.MustCompile(`(?i)(\bbucket(?:[-_ ]?name)?` + keyValue + `)[A-Za-z0-9._-]+`), "${1}" + storeMark},
}

// RedactObjectStore takes the object store's address, bucket and access keys out of database log lines.
func RedactObjectStore(lines string) string {
	for _, step := range storePatterns {
		lines = step.pattern.ReplaceAllString(lines, step.replace)
	}
	return lines
}
