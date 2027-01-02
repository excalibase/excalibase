package apphost

import "testing"

const (
	hintReadOnly = "The app tried to write somewhere that is read-only. Its files are read-only; it can write to /tmp, /var/cache, /var/run, its disk and any VOLUME path its image declares. Point its cache, pid and temporary files there. An image that has to change its own program files when it starts cannot run here. Use another image, or build your own from it that writes those files to /tmp or to its disk."
	hintLogin    = "Its log shows a login to a database that was refused, which may be the reason. Check the user name, the password and the database name in the app's variables."
	hintConnect  = "Its log shows a connection that failed, which may be the reason. If that is its database, check the address and the port in the app's variables and that the database is running. If it is another app of this project, turn on the private network in the project's settings."
)

func TestLogHint_ReadsWhatRealProgramsWrite(t *testing.T) {
	for line, want := range map[string]string{
		"sh: line 0: can't create /app.js: Read-only file system":                                              hintReadOnly,
		"mkdir: can't create directory '/app': Read-only file system":                                          hintReadOnly,
		"Error: EROFS: read-only file system, open '/app/.next/x'":                                             hintReadOnly,
		`psql: error: could not translate host name "db.nowhere" to address: Try again`:                        hintConnect,
		`psql: error: connection to server at "127.0.0.1", port 5432 failed: Connection refused`:               hintConnect,
		`psql: error: connection to server at "10.0.0.9", port 5432 failed: timeout expired`:                   hintConnect,
		"Error: connect ECONNREFUSED 127.0.0.1:1":                                                              hintConnect,
		"Error: connect ETIMEDOUT 10.0.0.9:5432":                                                               hintConnect,
		"Error: getaddrinfo ENOTFOUND db.nowhere.invalid":                                                      hintConnect,
		"Error: Connection terminated due to connection timeout":                                               hintConnect,
		"dial tcp 10.0.0.9:6379: i/o timeout":                                                                  hintConnect,
		"dial tcp: lookup db on 10.43.0.10:53: no such host":                                                   hintConnect,
		"Error: P1001: Can't reach database server at `db:5432`":                                               hintConnect,
		"java.net.SocketTimeoutException: connect timed out":                                                   hintConnect,
		`psql: error: connection to server failed: FATAL:  password authentication failed for user "postgres"`: hintLogin,
		`psql: error: connection to server failed: FATAL:  database "nope" does not exist`:                     hintLogin,
		"ERROR 1045 (28000): Access denied for user 'app'@'10.0.0.1' (using password: YES)":                    hintLogin,
		"ERROR 1049 (42000): Unknown database 'shop'":                                                          hintLogin,
		"":                                 "",
		"TypeError: SECRET_KEY is not set": "",
		"permission denied: /app/data":     "",
		"listening on port 3000, request timeout is 30s": "",
	} {
		if got := LogHint(line); got != want {
			t.Errorf("%q:\n got %q\nwant %q", line, got, want)
		}
	}
}

func TestLogHint_TheLastKnownLineCounts(t *testing.T) {
	const log = "mkdir: read-only file system\nconnect ECONNREFUSED 10.0.0.9:5432\nbye"
	if got := LogHint(log); got != hintConnect {
		t.Error(got)
	}
}
